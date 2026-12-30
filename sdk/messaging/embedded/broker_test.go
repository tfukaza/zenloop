package embedded_test

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"

	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/tracing"
)

type tracedEvents struct {
	tracing.ProcessorBase
	mu     sync.Mutex
	events []tracing.Event
}

func (r *tracedEvents) OnEvent(_ context.Context, e tracing.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, e)
}

func TestTracingRecordsEveryMessagingEventKind(t *testing.T) {
	kinds := []messaging.EventKind{
		messaging.Registered, messaging.Unregistered, messaging.Published, messaging.Inspected,
		messaging.Consumed, messaging.ConsumeFailed, messaging.Rejected, messaging.Closed,
		messaging.ChannelCreated, messaging.Subscribed, messaging.Unsubscribed,
		messaging.ChannelClosing, messaging.ChannelReopened, messaging.ChannelDeleted,
	}
	traced := new(tracedEvents)
	provider, err := tracing.NewProvider(tracing.Config{Processors: []tracing.Processor{traced}})
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var observed []messaging.Event
	cfg := config()
	cfg.Tracing = provider
	cfg.Callbacks.OnEvent = func(ec messaging.EventContext) {
		mu.Lock()
		defer mu.Unlock()
		observed = append(observed, ec.Event)
	}
	b, ctx := setup(t, cfg)
	owner := register(t, ctx, b, "owner")
	member := register(t, ctx, b, "member")
	id := createChannel(t, ctx, owner, "team", messaging.ChannelOptions{})
	subscribe(t, ctx, member, "team", messaging.ChannelOptions{})
	if _, err := owner.Publish(ctx, id, messaging.Outgoing{Body: "pending"}); err != nil {
		t.Fatal(err)
	}
	pendingBodies(t, ctx, member, "pending")
	saveErr := errors.New("save failed")
	if _, err := member.Consume(ctx, options(), func(context.Context, []messaging.Message) error { return saveErr }); !errors.Is(err, saveErr) {
		t.Fatal("failed save:", err)
	}
	if err := owner.DeleteChannel(ctx, id, messaging.DeleteChannelOptions{}); !errors.Is(err, messaging.ErrNotEmpty) {
		t.Fatal("deletion with pending messages:", err)
	}
	if n, err := member.Consume(ctx, options(), func(context.Context, []messaging.Message) error { return nil }); err != nil || n != 1 {
		t.Fatalf("successful save: %d %v", n, err)
	}
	if err := member.Unsubscribe(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := owner.DeleteChannel(ctx, id, messaging.DeleteChannelOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := b.Unregister(ctx, member.ID()); err != nil {
		t.Fatal(err)
	}
	if err := b.Close(ctx); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	defer mu.Unlock()
	traced.mu.Lock()
	defer traced.mu.Unlock()
	if len(traced.events) != len(observed) {
		t.Fatalf("traced %d events for %d messaging events", len(traced.events), len(observed))
	}
	seen := make(map[messaging.EventKind]bool)
	for i, e := range observed {
		seen[e.Kind] = true
		got := traced.events[i]
		attributes := map[string]string{"operation": string(e.Operation), "agent_id": e.AgentID, "recipient_id": e.RecipientID, "queue": string(e.Queue)}
		measurements := map[string]float64{"count": float64(e.Count), "bytes": float64(e.Bytes)}
		if got.Kind != "messaging."+string(e.Kind) || !reflect.DeepEqual(got.Attributes, attributes) || !reflect.DeepEqual(got.Measurements, measurements) {
			t.Errorf("%s event traced as %+v", e.Kind, got)
		}
	}
	for _, kind := range kinds {
		if !seen[kind] {
			t.Errorf("scenario produced no %s event", kind)
		}
	}
}
