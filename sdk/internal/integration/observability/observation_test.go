package observability_test

import (
	"context"
	"errors"
	"testing"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/model"

	"github.com/tfukaza/zenloop/sdk/internal/integration/testkit"
)

func TestQueuedMessageInspection(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	first := true
	s := testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(ctx context.Context, _ model.Request) (model.Response, error) {
		if first {
			first = false
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
				return model.Response{}, ctx.Err()
			}
		}
		return testkit.Completion("done"), nil
	})}})
	if err := s.Start("start"); err != nil {
		t.Fatal(err)
	}
	testkit.AwaitSignal(t, entered, "model entry")
	var ids []sdk.OperationID
	for i, text := range []string{"A", "B", "C"} {
		urgency := messaging.Normal
		if i == 1 {
			urgency = messaging.Urgent
		}
		h, err := s.Submit(t.Context(), sdk.Operation{Input: &sdk.UserMessage{Text: text}, Urgency: urgency})
		if err != nil {
			t.Fatal(err)
		}
		if h.ID() == "" {
			t.Fatal("empty operation identity")
		}
		ids = append(ids, h.ID())
	}
	prompt := "updated"
	if _, err := s.Submit(t.Context(), sdk.Operation{Update: &sdk.AgentUpdate{Parameters: sdk.AgentParametersUpdate{SystemPrompt: &prompt}}}); err != nil {
		t.Fatal(err)
	}
	got := s.QueuedMessages()
	if len(got) != 3 || got[0].ID != ids[1] || got[1].ID != ids[0] || got[2].ID != ids[2] {
		t.Fatalf("queue order: %+v", got)
	}
	got[0].Text = "mutated"
	if s.QueuedMessages()[0].Text != "B" {
		t.Fatal("snapshot aliases queue")
	}
	close(release)
	if err := s.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(s.QueuedMessages()) != 0 {
		t.Fatal("claimed messages remain queued")
	}
}

func TestSessionSubscriptionLifecycle(t *testing.T) {
	s := testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) { return testkit.Completion("done"), nil })}})
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.Observe(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled subscribe: %v", err)
	}
	a, err := s.Observe(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.Observe(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	a.Close()
	a.Close()
	if _, open := <-a.Changed; open {
		t.Fatal("closed observer remains open")
	}
	if err := s.Start("start"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := s.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	testkit.AwaitSignal(t, b.Changed, "committed notification")
	if s.History().Len() != 2 {
		t.Fatal("completed conversation unavailable")
	}
	if _, ok := s.Work("unknown"); ok {
		t.Fatal("unknown work exists")
	}
	if err := s.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	for range b.Changed {
	}
	if _, err := s.Observe(t.Context()); !errors.Is(err, sdk.ErrSessionClosed) {
		t.Fatalf("closed subscribe: %v", err)
	}
	b.Close()
}

func TestSubscriptionCancellationDoesNotCancelSession(t *testing.T) {
	s := testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) { return testkit.Completion("done"), nil })}})
	ctx, cancel := context.WithCancel(t.Context())
	sub, err := s.Observe(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	for range sub.Changed {
	}
	if s.Closed() {
		t.Fatal("observer cancellation stopped session")
	}
	if err := s.Start("still running"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
}
