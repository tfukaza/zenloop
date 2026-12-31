package delivery_test

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/model"

	"github.com/tfukaza/zenloop/sdk/internal/integration/testkit"
)

func TestDeliveryLifecycleOutcomes(t *testing.T) {
	failure := errors.New("delivery rejected")
	for _, tc := range []struct {
		name        string
		want        []string
		disposition sdk.DeliveryDisposition
		saved       int
		fails       bool
	}{
		{"success", []string{"before", "decision", "format", "after"}, sdk.DeliveryDelivered, 1, false},
		{"before failure", []string{"before", "after"}, sdk.DeliveryFailed, 0, true},
		{"deferred", []string{"before", "decision", "after"}, sdk.DeliveryDeferredDisposition, 0, false},
		{"decision failure", []string{"before", "decision", "after"}, sdk.DeliveryFailed, 0, true},
		{"format failure", []string{"before", "decision", "format", "after"}, sdk.DeliveryFailed, 0, true},
		{"after only", []string{"after"}, sdk.DeliveryDelivered, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := testkit.DeliveryContext(t)
			broker := testkit.LifecycleBroker(t)
			sender := testkit.DeliverySender(t, broker)
			var order []string
			var outcome sdk.DeliveryResultContext
			callbacks := sdk.AgentCallbacks{AfterDelivery: []sdk.AfterDeliveryCallback{func(c sdk.DeliveryResultContext) {
				if err := c.Context.Err(); err != nil {
					t.Errorf("uncanceled delivery observer received canceled context: %v", err)
				}
				order = append(order, "after")
				outcome = c
			}}}
			if tc.name != "after only" {
				callbacks.BeforeDelivery = []sdk.BeforeDeliveryCallback{func(c sdk.DeliveryContext) error {
					order = append(order, "before")
					c.Messages[0].Body = "mutated"
					c.Agent.Name = "mutated"
					if tc.name == "before failure" {
						return failure
					}
					return nil
				}}
				callbacks.ShouldDeliver = func(c sdk.DeliveryContext) (bool, error) {
					order = append(order, "decision")
					if c.Messages[0].Body != "original" || c.Agent.Name == "mutated" {
						t.Error("before mutation escaped")
					}
					if tc.name == "decision failure" {
						return false, failure
					}
					return tc.name != "deferred", nil
				}
				callbacks.FormatDelivery = func(c sdk.DeliveryContext) (string, error) {
					order = append(order, "format")
					if tc.name == "format failure" {
						return "", failure
					}
					return sdk.DefaultFormatDelivery(c)
				}
			}
			s := testkit.NewDeliverySession(t, &sdk.Agent{Callbacks: callbacks}, sdk.SessionConfig{Messaging: broker, WorkQueue: sdk.WorkQueueConfig{DisableIdleWakeup: true}})
			receipt := testkit.PublishDelivery(t, sender, s, "original", messaging.Normal)
			n, err := s.DeliverPending(ctx)
			if n != tc.saved || (err != nil) != tc.fails || errors.Is(err, failure) != tc.fails {
				t.Fatalf("delivery count=%d error=%v", n, err)
			}
			if !reflect.DeepEqual(order, tc.want) || outcome.Disposition != tc.disposition || outcome.SavedMessages != tc.saved || (outcome.Err != nil) != tc.fails || errors.Is(outcome.Err, failure) != tc.fails {
				t.Fatalf("order=%v outcome=%+v", order, outcome)
			}
			if len(outcome.Messages) != 1 || outcome.Messages[0].ID != receipt.MessageID || outcome.Messages[0].Body != "original" || outcome.Agent.Name == "mutated" {
				t.Fatalf("outcome snapshot: %+v", outcome)
			}
			outcome.Messages[0].Body = "late mutation"
			pending, err := s.PeekMessages(ctx, messaging.ReadOptions{MaxMessages: 1, MaxBytes: 1024})
			if err != nil || len(pending) != 1-tc.saved {
				t.Fatalf("pending=%+v err=%v", pending, err)
			}
			if tc.saved == 1 {
				if got := s.History(); got.Len() != 1 || got.At(0).Text() != testkit.DeliveryText(receipt, sender, "original") {
					t.Fatalf("history=%+v", got)
				}
				order = nil
				if n, err := s.DeliverPending(ctx); n != 0 || err != nil || len(order) != 0 {
					t.Fatalf("empty batch ran callbacks: %d %v %v", n, err, order)
				}
			} else if s.History().Len() != 0 {
				t.Fatal("failed/deferred batch changed history")
			}
		})
	}
}

func TestDeliveryCallbacksUpdateAtNextReservation(t *testing.T) {
	ctx := testkit.DeliveryContext(t)
	broker := testkit.LifecycleBroker(t)
	sender := testkit.DeliverySender(t, broker)
	entered, release := make(chan struct{}), make(chan struct{})
	var unblock sync.Once
	defer unblock.Do(func() { close(release) })
	closed := make(chan string, 4)
	var first atomic.Bool
	callbacks := sdk.AgentCallbacks{
		BeforeDelivery: []sdk.BeforeDeliveryCallback{func(c sdk.DeliveryContext) error {
			if first.CompareAndSwap(false, true) {
				close(entered)
				select {
				case <-release:
				case <-c.Done():
					return c.Err()
				}
			}
			return nil
		}},
		AfterDelivery: []sdk.AfterDeliveryCallback{func(sdk.DeliveryResultContext) { closed <- "old" }},
	}
	s := testkit.NewDeliverySession(t, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) { return testkit.Completion("done"), nil })}, Callbacks: callbacks}, sdk.SessionConfig{Messaging: broker, WorkQueue: sdk.WorkQueueConfig{DisableIdleWakeup: true}})
	testkit.PublishDelivery(t, sender, s, "first", messaging.Normal)
	delivered := make(chan error, 1)
	go func() { _, err := s.DeliverPending(ctx); delivered <- err }()
	testkit.AwaitSignal(t, entered, "old callback")
	before := []sdk.BeforeDeliveryCallback{func(sdk.DeliveryContext) error { return nil }}
	after := []sdk.AfterDeliveryCallback{func(sdk.DeliveryResultContext) { closed <- "new" }}
	format := sdk.FormatDeliveryCallback(func(sdk.DeliveryContext) (string, error) { return "replacement", nil })
	h, err := s.Update(ctx, sdk.AgentUpdate{Callbacks: sdk.AgentCallbacksUpdate{BeforeDelivery: &before, AfterDelivery: &after, FormatDelivery: &format}})
	if err != nil {
		t.Fatal(err)
	}
	unblock.Do(func() { close(release) })
	select {
	case err := <-delivered:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if got := <-closed; got != "old" {
		t.Fatalf("inflight callback changed: %q", got)
	}
	if err := h.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	testkit.PublishDelivery(t, sender, s, "second", messaging.Normal)
	if n, err := s.DeliverPending(ctx); n != 1 || err != nil {
		t.Fatalf("new delivery %d %v", n, err)
	}
	if got := <-closed; got != "new" {
		t.Fatalf("next reservation callback=%q", got)
	}
	history := s.History()
	if history.At(history.Len()-1).Text() != "replacement" {
		t.Fatalf("new formatter missing: %+v", history)
	}
	before, after, format = nil, nil, nil
	h, err = s.Update(ctx, sdk.AgentUpdate{Callbacks: sdk.AgentCallbacksUpdate{BeforeDelivery: &before, AfterDelivery: &after, FormatDelivery: &format}})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	receipt := testkit.PublishDelivery(t, sender, s, "third", messaging.Normal)
	if n, err := s.DeliverPending(ctx); n != 1 || err != nil {
		t.Fatalf("default delivery %d %v", n, err)
	}
	history = s.History()
	if history.At(history.Len()-1).Text() != testkit.DeliveryText(receipt, sender, "third") {
		t.Fatal("nil update did not restore formatter")
	}
	select {
	case got := <-closed:
		t.Fatalf("cleared observer ran: %q", got)
	default:
	}
}
