package scheduler_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/messaging"

	"github.com/tfukaza/zenloop/sdk/internal/integration/testkit"
)

func TestIdleDeliveryWorkerJoinsShutdown(t *testing.T) {
	for _, action := range []string{"close", "delete"} {
		t.Run(action, func(t *testing.T) {
			ctx := testkit.DeliveryContext(t)
			broker := testkit.LifecycleBroker(t)
			sender := testkit.DeliverySender(t, broker)
			entered, canceled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
			var unblock sync.Once
			defer unblock.Do(func() { close(release) })
			observed := make(chan sdk.DeliveryResultContext, 1)
			s := testkit.NewDeliverySession(t, &sdk.Agent{Callbacks: sdk.AgentCallbacks{
				BeforeDelivery: []sdk.BeforeDeliveryCallback{func(c sdk.DeliveryContext) error {
					close(entered)
					<-c.Done()
					close(canceled)
					<-release
					return c.Err()
				}},
				AfterDelivery: []sdk.AfterDeliveryCallback{func(c sdk.DeliveryResultContext) { observed <- c }},
			}}, sdk.SessionConfig{Messaging: broker})
			testkit.PublishDelivery(t, sender, s, "cancel-before-save", messaging.Normal)
			testkit.AwaitSignal(t, entered, "scheduler callback")
			stopped := make(chan error, 1)
			go func() {
				if action == "close" {
					stopped <- s.Close(ctx)
				} else {
					stopped <- s.Delete(ctx)
				}
			}()
			testkit.AwaitSignal(t, canceled, "scheduler lifetime cancellation")
			select {
			case err := <-stopped:
				t.Fatalf("teardown escaped live callback: %v", err)
			default:
			}
			unblock.Do(func() { close(release) })
			select {
			case outcome := <-observed:
				if outcome.Context.Err() != context.Canceled || outcome.Disposition != sdk.DeliveryFailed || outcome.SavedMessages != 0 || !errors.Is(outcome.Err, context.Canceled) {
					t.Fatalf("canceled observer: %+v", outcome)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			select {
			case err := <-stopped:
				if err != nil {
					t.Fatal(err)
				}
			case <-ctx.Done():
				t.Fatal("teardown did not join scheduler worker")
			}
			if s.History().Len() != 0 {
				t.Fatal("canceled scheduler saved message")
			}
		})
	}
}
