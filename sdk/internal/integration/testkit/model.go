package testkit

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
)

type ModelFunc func(context.Context, model.Request) (model.Response, error)

func (ModelFunc) ModelID() string { return "test" }

func (f ModelFunc) Generate(ctx context.Context, r model.Request) (model.Response, error) {
	return f(ctx, r)
}

func Completion(text string) model.Response {
	return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: text}), StopReason: model.Complete, Usage: model.Usage{InputTokens: 3, OutputTokens: 2, TotalTokens: 5}}
}

func Batch(calls ...model.ToolCall) model.Response {
	return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "working", ToolCalls: calls}), StopReason: model.ToolCalls}
}

func Call(id, name string) model.ToolCall {
	return model.NewToolCall(model.ToolCallInput{ID: id, Name: name, Arguments: json.RawMessage(`{}`)})
}

func Spec(name string) tool.Definition {
	return tool.Definition{Name: name, Parameters: map[string]any{"type": "object", "properties": map[string]any{}}, OutputSchema: tool.TextSchema()}
}

// modelStep answers one model call.
type ModelStep func(context.Context, model.Request) (model.Response, error)

// scriptedModel replays one step per call. A call beyond the script fails the
// test, so an unexpected task or turn cannot pass silently; settled reports
// steps that never ran.
type ScriptedModel struct {
	t     *testing.T
	name  string
	mu    sync.Mutex
	steps []ModelStep
	calls int
}

func NewScriptedModel(t *testing.T, name string, steps ...ModelStep) *ScriptedModel {
	return &ScriptedModel{t: t, name: name, steps: steps}
}

func (m *ScriptedModel) ModelID() string { return "scripted-" + m.name }

func (m *ScriptedModel) Generate(ctx context.Context, r model.Request) (model.Response, error) {
	m.mu.Lock()
	call := m.calls
	m.calls++
	var step ModelStep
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

func (m *ScriptedModel) Then(steps ...ModelStep) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.steps = append(m.steps, steps...)
}

func (m *ScriptedModel) Count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calls
}

// settled fails the test unless every scripted step ran exactly once.
func (m *ScriptedModel) Settled() {
	m.t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.calls != len(m.steps) {
		m.t.Errorf("%s model made %d calls, script has %d", m.name, m.calls, len(m.steps))
	}
}

func Replies(text string) ModelStep {
	return func(context.Context, model.Request) (model.Response, error) { return Completion(text), nil }
}

func FailsWith(err error) ModelStep {
	return func(context.Context, model.Request) (model.Response, error) { return model.Response{}, err }
}

func BlocksUntilCanceled(c context.Context, _ model.Request) (model.Response, error) {
	<-c.Done()
	return model.Response{}, c.Err()
}

// blocksPastCancel observes cancellation, then keeps running until release closes.
func BlocksPastCancel(release <-chan struct{}) ModelStep {
	return func(c context.Context, _ model.Request) (model.Response, error) {
		<-c.Done()
		<-release
		return model.Response{}, c.Err()
	}
}

func CallsTool(name string, arguments any) ModelStep {
	return func(context.Context, model.Request) (model.Response, error) {
		raw, err := json.Marshal(arguments)
		if err != nil {
			return model.Response{}, err
		}
		return Batch(model.NewToolCall(model.ToolCallInput{ID: "call-" + name, Name: name, Arguments: raw})), nil
	}
}

// receiving fails the test unless the request's conversation contains every
// fragment, then runs next.
func Receiving(t *testing.T, next ModelStep, fragments ...string) ModelStep {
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
