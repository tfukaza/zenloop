package embedded

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/tfukaza/zenloop/sdk/messaging"
)

// TestUnsubscribeRemembersTransientDeletion delays only a waiter's notification
// delivery, reproducing a scheduler that resumes it after deletion or rollback.
func TestUnsubscribeRemembersTransientDeletion(t *testing.T) {
	for _, outcome := range []string{"reopened", "deleted"} {
		t.Run(outcome, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx := t.Context()
				deleteCtx, cancelDelete := context.WithCancel(ctx)
				defer cancelDelete()
				closing := make(chan struct{})
				cfg := messaging.Config{Limits: messaging.Limits{
					MaxAgents: 1, MaxChannels: 1, MaxPendingMessages: 8, MaxPendingBytes: 128,
					MaxInboxMessages: 8, MaxInboxBytes: 128, MaxMessageBytes: 128,
				}}
				cfg.Callbacks.OnEvent = func(ec messaging.EventContext) {
					if ec.Event.Kind == messaging.ChannelClosing {
						close(closing)
						if outcome == "reopened" {
							cancelDelete()
						}
					}
				}
				api, err := New(ctx, cfg)
				if err != nil {
					t.Fatal(err)
				}
				b := api.(*broker)
				release := make(chan struct{})
				var once sync.Once
				open := func() { once.Do(func() { close(release) }) }
				defer func() {
					open()
					if err := b.Close(context.Background()); err != nil {
						t.Error(err)
					}
				}()
				a, err := b.Register(ctx, "a")
				if err != nil {
					t.Fatal(err)
				}
				echo := true
				id, err := a.CreateChannel(ctx, "team", messaging.ChannelOptions{Echo: &echo})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := a.Publish(ctx, id, messaging.Outgoing{Body: "retained"}); err != nil {
					t.Fatal(err)
				}
				opts := messaging.ReadOptions{MaxMessages: 8, MaxBytes: 128}
				entered, saved := make(chan struct{}), make(chan error, 1)
				saveErr := errors.New("save failed")
				go func() {
					_, err := a.Consume(ctx, opts, func(context.Context, []messaging.Message) error {
						close(entered)
						<-release
						return saveErr
					})
					saved <- err
				}()
				<-entered
				unsubscribed := make(chan error, 1)
				go func() { unsubscribed <- a.Unsubscribe(ctx, id) }()
				synctest.Wait()
				select {
				case err := <-unsubscribed:
					t.Fatal("unsubscribe did not wait for save:", err)
				default:
				}
				b.mu.Lock()
				delayed := b.changed
				b.changed = nil
				b.mu.Unlock()
				if delayed == nil {
					t.Fatal("unsubscribe did not register its wait")
				}
				deletion := make(chan error, 1)
				go func() { deletion <- b.DeleteChannel(deleteCtx, id, messaging.DeleteChannelOptions{Discard: true}) }()
				<-closing
				synctest.Wait()
				if outcome == "deleted" {
					open()
					if err := <-saved; !errors.Is(err, saveErr) {
						t.Fatal("save outcome:", err)
					}
				}
				deleteErr := <-deletion
				if outcome == "reopened" && !errors.Is(deleteErr, context.Canceled) || outcome == "deleted" && deleteErr != nil {
					t.Fatal("deletion outcome:", deleteErr)
				}
				// Resume the parked unsubscribe only after real deletion or rollback finishes.
				close(delayed)
				synctest.Wait()
				if outcome == "reopened" {
					open()
					if err := <-saved; !errors.Is(err, saveErr) {
						t.Fatal("save outcome:", err)
					}
				}
				if err := <-unsubscribed; !errors.Is(err, messaging.ErrChannelClosing) {
					t.Fatal("unsubscribe forgot a deletion that started while waiting:", err)
				}
				batch, err := a.Peek(ctx, opts)
				if err != nil {
					t.Fatal(err)
				}
				queues, err := b.Channels(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if outcome == "reopened" {
					if len(batch) != 1 || batch[0].Body != "retained" || batch[0].Queue != id {
						t.Fatalf("interrupted unsubscribe changed pending: %+v", batch)
					}
					if len(queues) != 1 || queues[0].Closing || queues[0].Subscribers != 1 {
						t.Fatalf("interrupted unsubscribe changed membership: %+v", queues)
					}
				} else if len(batch) != 0 || len(queues) != 0 {
					t.Fatalf("deletion left pending or channel: %+v %+v", batch, queues)
				}
			})
		})
	}
}
