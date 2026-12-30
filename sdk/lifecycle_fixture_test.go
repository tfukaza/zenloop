package sdk_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"
	"github.com/tfukaza/zenloop/sdk/tracing"
)

// modelStep answers one model call.
type modelStep func(context.Context, model.Request) (model.Response, error)

// scriptedModel replays one step per call. A call beyond the script fails the
// test, so an unexpected task or turn cannot pass silently; settled reports
// steps that never ran.
type scriptedModel struct {
	t     *testing.T
	name  string
	mu    sync.Mutex
	steps []modelStep
	calls int
}

func newScriptedModel(t *testing.T, name string, steps ...modelStep) *scriptedModel {
	return &scriptedModel{t: t, name: name, steps: steps}
}

func (m *scriptedModel) ModelID() string { return "scripted-" + m.name }

func (m *scriptedModel) Generate(ctx context.Context, r model.Request) (model.Response, error) {
	m.mu.Lock()
	call := m.calls
	m.calls++
	var step modelStep
	if call < len(m.steps) {
		step = m.steps[call]
	}
	m.mu.Unlock()
	if step == nil {
		m.t.Errorf("%s model: unexpected call %d", m.name, call+1)
		return model.Response{}, errors.New("unexpected model call")
	}
	return step(ctx, r)
}

func (m *scriptedModel) then(steps ...modelStep) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.steps = append(m.steps, steps...)
}

func (m *scriptedModel) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calls
}

// settled fails the test unless every scripted step ran exactly once.
func (m *scriptedModel) settled() {
	m.t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.calls != len(m.steps) {
		m.t.Errorf("%s model made %d calls, script has %d", m.name, m.calls, len(m.steps))
	}
}

func replies(text string) modelStep {
	return func(context.Context, model.Request) (model.Response, error) { return completion(text), nil }
}

func failsWith(err error) modelStep {
	return func(context.Context, model.Request) (model.Response, error) { return model.Response{}, err }
}

func blocksUntilCanceled(c context.Context, _ model.Request) (model.Response, error) {
	<-c.Done()
	return model.Response{}, c.Err()
}

// blocksPastCancel observes cancellation, then keeps running until release closes.
func blocksPastCancel(release <-chan struct{}) modelStep {
	return func(c context.Context, _ model.Request) (model.Response, error) {
		<-c.Done()
		<-release
		return model.Response{}, c.Err()
	}
}

func callsTool(name string, arguments any) modelStep {
	return func(context.Context, model.Request) (model.Response, error) {
		raw, err := json.Marshal(arguments)
		if err != nil {
			return model.Response{}, err
		}
		return batch(model.NewToolCall(model.ToolCallInput{ID: "call-" + name, Name: name, Arguments: raw})), nil
	}
}

// receiving fails the test unless the request's conversation contains every
// fragment, then runs next.
func receiving(t *testing.T, next modelStep, fragments ...string) modelStep {
	return func(c context.Context, r model.Request) (model.Response, error) {
		var text strings.Builder
		for _, message := range r.Messages().All() {
			text.WriteString(message.Text())
			text.WriteByte('\n')
		}
		for _, fragment := range fragments {
			if !strings.Contains(text.String(), fragment) {
				t.Errorf("model request lacks %q:\n%s", fragment, text.String())
			}
		}
		return next(c, r)
	}
}

// heldTool returns a background tool named hold that runs until canceled.
func heldTool(t *testing.T) tool.Tool {
	t.Helper()
	held, err := tool.WithExecution(tooltest.Fixture{Spec: spec("hold"), Fn: func(c tool.Context, _ json.RawMessage) (json.RawMessage, error) {
		<-c.Done()
		return nil, c.Err()
	}}, tool.ExecutionOptions{Mode: tool.BackgroundOnly})
	if err != nil {
		t.Fatal(err)
	}
	return held
}

// inboxHooks lets a test hold, fail, or observe one agent's broker operations.
// Hooks are keyed by agent ID and may be installed after registration.
type inboxHooks struct {
	mu             sync.Mutex
	beforeConsume  map[string]func(context.Context)
	afterSave      map[string]error
	afterSaveCall  map[string]func(context.Context)
	unregister     map[string]error
	heldUnregister map[string]<-chan struct{}
	beforeRegister func(ctx context.Context, id string) error
	beforeReserve  func(ctx context.Context) error
	// detachRegister makes registration ignore its caller's cancellation.
	detachRegister bool
	registered     []string
	unregistered   []string
}

// holdUnregister keeps the agent's Unregister from returning until release closes.
func (h *inboxHooks) holdUnregister(id string, release <-chan struct{}) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.heldUnregister == nil {
		h.heldUnregister = make(map[string]<-chan struct{})
	}
	h.heldUnregister[id] = release
}

// onRegister runs before every later registration; a non-nil error fails it.
func (h *inboxHooks) onRegister(before func(ctx context.Context, id string) error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.beforeRegister = before
}

// leaked returns the IDs that were registered and never unregistered.
func (h *inboxHooks) leaked() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var ids []string
	for _, id := range h.registered {
		if !slices.Contains(h.unregistered, id) {
			ids = append(ids, id)
		}
	}
	return ids
}

// holdNextConsume blocks the agent's next Consume until release closes or the
// consume is canceled. The reservation that called Consume stays held meanwhile.
func (h *inboxHooks) holdNextConsume(id string, release <-chan struct{}) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.beforeConsume == nil {
		h.beforeConsume = make(map[string]func(context.Context))
	}
	h.beforeConsume[id] = func(ctx context.Context) {
		select {
		case <-release:
		case <-ctx.Done():
		}
	}
}

// failAfterSave makes every later Consume that saved messages report err.
func (h *inboxHooks) failAfterSave(id string, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.afterSave == nil {
		h.afterSave = make(map[string]error)
	}
	h.afterSave[id] = err
}

// onAfterSave runs once the agent's failing consume has saved its messages and
// before the failure set by failAfterSave is reported.
func (h *inboxHooks) onAfterSave(id string, saved func(context.Context)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.afterSaveCall == nil {
		h.afterSaveCall = make(map[string]func(context.Context))
	}
	h.afterSaveCall[id] = saved
}

func (h *inboxHooks) failUnregister(id string, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.unregister == nil {
		h.unregister = make(map[string]error)
	}
	h.unregister[id] = err
}

type hookedBroker struct {
	messaging.Broker
	hooks *inboxHooks
}

func (b hookedBroker) Register(ctx context.Context, id string) (messaging.Agent, error) {
	b.hooks.mu.Lock()
	before, detach := b.hooks.beforeRegister, b.hooks.detachRegister
	b.hooks.mu.Unlock()
	if before != nil {
		if err := before(ctx, id); err != nil {
			return nil, err
		}
	}
	if detach {
		ctx = context.WithoutCancel(ctx)
	}
	a, err := b.Broker.Register(ctx, id)
	if err != nil {
		return nil, err
	}
	b.hooks.mu.Lock()
	b.hooks.registered = append(b.hooks.registered, id)
	b.hooks.mu.Unlock()
	return hookedInbox{Agent: a, id: id, hooks: b.hooks}, nil
}

// onReserveIDs runs before every identity reservation; an error fails it.
func (h *inboxHooks) onReserveIDs(before func(ctx context.Context) error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.beforeReserve = before
}

// exhaustReservedIDs uses up the identities the session reserved ahead, so
// that the next one it needs must come from the broker.
func (h *inboxHooks) exhaustReservedIDs(t *testing.T, ctx context.Context, s *sdk.Session) {
	t.Helper()
	exhausted := errors.New("no identities left")
	h.onReserveIDs(func(context.Context) error { return exhausted })
	defer h.onReserveIDs(nil)
	for range 64 {
		_, err := s.NewID(ctx, "probe")
		if errors.Is(err, exhausted) {
			return
		}
		if err != nil {
			t.Fatalf("using up reserved identities: %v", err)
		}
	}
	t.Fatal("reserved identities never ran out")
}

func (b hookedBroker) ReserveIDs(ctx context.Context, count int) ([]string, error) {
	b.hooks.mu.Lock()
	before := b.hooks.beforeReserve
	b.hooks.mu.Unlock()
	if before != nil {
		if err := before(ctx); err != nil {
			return nil, err
		}
	}
	return b.Broker.ReserveIDs(ctx, count)
}

func (b hookedBroker) Unregister(ctx context.Context, id string) error {
	b.hooks.mu.Lock()
	failure, held := b.hooks.unregister[id], b.hooks.heldUnregister[id]
	b.hooks.unregistered = append(b.hooks.unregistered, id)
	b.hooks.mu.Unlock()
	if held != nil {
		<-held
	}
	return errors.Join(b.Broker.Unregister(ctx, id), failure)
}

type hookedInbox struct {
	messaging.Agent
	id    string
	hooks *inboxHooks
}

func (a hookedInbox) Consume(ctx context.Context, opts messaging.ReadOptions, handler messaging.Handler) (int, error) {
	a.hooks.mu.Lock()
	hold := a.hooks.beforeConsume[a.id]
	delete(a.hooks.beforeConsume, a.id)
	failure, saved := a.hooks.afterSave[a.id], a.hooks.afterSaveCall[a.id]
	a.hooks.mu.Unlock()
	if hold != nil {
		hold(ctx)
	}
	n, err := a.Agent.Consume(ctx, opts, handler)
	if err == nil && n > 0 && failure != nil {
		if saved != nil {
			saved(ctx)
		}
		return 0, failure
	}
	return n, err
}

// transcriptText returns every string recorded in a transcript file, joined by
// newlines, without depending on the record schema.
func transcriptText(t *testing.T, path string) string {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var text strings.Builder
	var collect func(any)
	collect = func(value any) {
		switch v := value.(type) {
		case string:
			text.WriteString(v)
			text.WriteByte('\n')
		case []any:
			for _, item := range v {
				collect(item)
			}
		case map[string]any:
			for _, item := range v {
				collect(item)
			}
		}
	}
	lines := bufio.NewScanner(file)
	lines.Buffer(nil, 1<<20)
	for lines.Scan() {
		var record any
		if err := json.Unmarshal(lines.Bytes(), &record); err != nil {
			t.Fatalf("transcript %s: %v", path, err)
		}
		collect(record)
	}
	if err := lines.Err(); err != nil {
		t.Fatal(err)
	}
	return text.String()
}

// sessionSpanOutcomes returns the outcome of every ended session span of the agent.
func sessionSpanOutcomes(records *runtimeTraceRecorder, agentID string) []string {
	records.mu.Lock()
	defer records.mu.Unlock()
	var outcomes []string
	for _, span := range records.ends {
		if span.Kind == tracing.KindSession && span.Name == agentID {
			outcomes = append(outcomes, span.Result.Outcome)
		}
	}
	return outcomes
}

// occurrences counts how many times target appears in err's tree of wrapped
// and joined errors.
func occurrences(err, target error) int {
	if err == nil {
		return 0
	}
	if err == target {
		return 1
	}
	switch wrapped := err.(type) {
	case interface{ Unwrap() []error }:
		count := 0
		for _, inner := range wrapped.Unwrap() {
			count += occurrences(inner, target)
		}
		return count
	case interface{ Unwrap() error }:
		return occurrences(wrapped.Unwrap(), target)
	}
	return 0
}
