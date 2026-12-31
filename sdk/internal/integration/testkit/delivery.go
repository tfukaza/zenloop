package testkit

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tracing"
)

func NewDeliverySession(t *testing.T, root *sdk.Agent, cfg sdk.SessionConfig, providers ...*tracing.Provider) *sdk.Session {
	t.Helper()
	cfg.WorkingDir = t.TempDir()
	if len(providers) > 0 {
		cfg.Tracing = providers[0]
	}
	if root == nil {
		root = &sdk.Agent{}
	}
	if root.Parameters.Model == nil {
		root.Parameters.Model = ModelFunc(func(context.Context, model.Request) (model.Response, error) {
			t.Error("delivery unexpectedly invoked the model")
			return model.Response{}, errors.New("unexpected model call")
		})
	}
	s, err := sdk.NewSession(t.Context(), root, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	return s
}

func DeliveryContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func DeliverySender(t *testing.T, b messaging.Broker) messaging.Agent {
	t.Helper()
	a, err := b.Register(t.Context(), "producer")
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func PublishDelivery(t *testing.T, sender messaging.Agent, receiver *sdk.Session, body string, urgency messaging.Urgency) messaging.Receipt {
	t.Helper()
	r, err := sender.Send(t.Context(), receiver.ID(), messaging.Outgoing{Body: body, Urgency: urgency})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func DeliveryText(r messaging.Receipt, sender messaging.Agent, body string) string {
	return fmt.Sprintf("[Message %s from %s to %s]\n%s\n", r.MessageID, sender.ID(), r.Queue, body)
}

// inboxHooks lets a test hold, fail, or observe one agent's broker operations.
// Hooks are keyed by agent ID and may be installed after registration.
type InboxHooks struct {
	mu             sync.Mutex
	beforeConsume  map[string]func(context.Context)
	afterSave      map[string]error
	afterSaveCall  map[string]func(context.Context)
	unregister     map[string]error
	heldUnregister map[string]<-chan struct{}
	beforeRegister func(ctx context.Context, id string) error
	beforeReserve  func(ctx context.Context) error
	// detachRegister makes registration ignore its caller's cancellation.
	DetachRegister bool
	registered     []string
	unregistered   []string
}

// holdUnregister keeps the agent's Unregister from returning until release closes.
func (h *InboxHooks) HoldUnregister(id string, release <-chan struct{}) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.heldUnregister == nil {
		h.heldUnregister = make(map[string]<-chan struct{})
	}
	h.heldUnregister[id] = release
}

// onRegister runs before every later registration; a non-nil error fails it.
func (h *InboxHooks) OnRegister(before func(ctx context.Context, id string) error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.beforeRegister = before
}

// leaked returns the IDs that were registered and never unregistered.
func (h *InboxHooks) Leaked() []string {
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
func (h *InboxHooks) HoldNextConsume(id string, release <-chan struct{}) {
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
func (h *InboxHooks) FailAfterSave(id string, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.afterSave == nil {
		h.afterSave = make(map[string]error)
	}
	h.afterSave[id] = err
}

// onAfterSave runs once the agent's failing consume has saved its messages and
// before the failure set by failAfterSave is reported.
func (h *InboxHooks) OnAfterSave(id string, saved func(context.Context)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.afterSaveCall == nil {
		h.afterSaveCall = make(map[string]func(context.Context))
	}
	h.afterSaveCall[id] = saved
}

func (h *InboxHooks) FailUnregister(id string, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.unregister == nil {
		h.unregister = make(map[string]error)
	}
	h.unregister[id] = err
}

func (h *InboxHooks) UnregistrationCount(id string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	count := 0
	for _, unregistered := range h.unregistered {
		if unregistered == id {
			count++
		}
	}
	return count
}

type HookedBroker struct {
	messaging.Broker
	Hooks *InboxHooks
}

func (b HookedBroker) Register(ctx context.Context, id string) (messaging.Agent, error) {
	b.Hooks.mu.Lock()
	before, detach := b.Hooks.beforeRegister, b.Hooks.DetachRegister
	b.Hooks.mu.Unlock()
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
	b.Hooks.mu.Lock()
	b.Hooks.registered = append(b.Hooks.registered, id)
	b.Hooks.mu.Unlock()
	return HookedInbox{Agent: a, id: id, hooks: b.Hooks}, nil
}

// onReserveIDs runs before every identity reservation; an error fails it.
func (h *InboxHooks) OnReserveIDs(before func(ctx context.Context) error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.beforeReserve = before
}

// exhaustReservedIDs uses up the identities the session reserved ahead, so
// that the next one it needs must come from the broker.
func (h *InboxHooks) ExhaustReservedIDs(t *testing.T, ctx context.Context, s *sdk.Session) {
	t.Helper()
	exhausted := errors.New("no identities left")
	h.OnReserveIDs(func(context.Context) error { return exhausted })
	defer h.OnReserveIDs(nil)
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

func (b HookedBroker) ReserveIDs(ctx context.Context, count int) ([]string, error) {
	b.Hooks.mu.Lock()
	before := b.Hooks.beforeReserve
	b.Hooks.mu.Unlock()
	if before != nil {
		if err := before(ctx); err != nil {
			return nil, err
		}
	}
	return b.Broker.ReserveIDs(ctx, count)
}

func (b HookedBroker) Unregister(ctx context.Context, id string) error {
	b.Hooks.mu.Lock()
	failure, held := b.Hooks.unregister[id], b.Hooks.heldUnregister[id]
	b.Hooks.unregistered = append(b.Hooks.unregistered, id)
	b.Hooks.mu.Unlock()
	if held != nil {
		<-held
	}
	return errors.Join(b.Broker.Unregister(ctx, id), failure)
}

type HookedInbox struct {
	messaging.Agent
	id    string
	hooks *InboxHooks
}

func (a HookedInbox) Consume(ctx context.Context, opts messaging.ReadOptions, handler messaging.Handler) (int, error) {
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
