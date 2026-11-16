package garden_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/model"
)

func TestSDKManualDeliveryTeardownJoinsRemoteAbort(t *testing.T) {
	for _, operation := range []string{"close", "delete"} {
		t.Run(operation, func(t *testing.T) {
			g := startGarden(t, nil)
			proxy := newFaultProxy(t, g)
			client := remoteClient(t, proxy.socket, g.cfg.Namespace)
			other := registered(t, client, "other")
			producer := registered(t, g.client(t), "producer")
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			entered := make(chan struct{})
			s := deliverySession(t, client, sdk.DeliveryConfig{DisableIdleWakeup: true}, sdk.AgentCallbacks{
				ShouldDeliver: func(c sdk.DeliveryContext) (bool, error) {
					close(entered)
					<-c.Done()
					return false, c.Err()
				},
			}, sdkDeliveryModel(func(context.Context, model.Request) (model.Response, error) {
				t.Error("manual delivery teardown invoked a model")
				return model.Response{}, errors.New("unexpected inference")
			}))
			inbox := s.Inbox()
			published(t, producer, inbox, "must not enter history", messaging.Normal)
			manualDone := make(chan error, 1)
			go func() {
				_, err := s.DeliverPending(ctx)
				manualDone <- err
			}()
			await(t, entered)
			abort := proxy.arm(t, "abort_consume", true)
			abort.pass = true
			teardownDone := make(chan error, 1)
			go func() {
				if operation == "close" {
					teardownDone <- s.Close(ctx)
				} else {
					teardownDone <- s.Delete(ctx)
				}
			}()
			await(t, abort.reached)
			assertConsumeAwaitingCleanup(t, manualDone)
			select {
			case err := <-teardownDone:
				t.Fatalf("SDK teardown escaped remote cleanup: %v", err)
			default:
			}
			abort.once.Do(func() { close(abort.release) })
			if err := doneError(t, manualDone); !errors.Is(err, context.Canceled) {
				t.Fatalf("manual cancellation: %v", err)
			}
			if err := doneError(t, teardownDone); err != nil {
				t.Fatalf("SDK teardown leaked a remote registration: %v", err)
			}
			if _, err := producer.Publish(ctx, inbox, messaging.Outgoing{Body: "late"}); !errors.Is(err, messaging.ErrUnknownQueue) {
				t.Fatalf("SDK teardown left its inbox registered: %v", err)
			}
			if _, err := other.Subscribe(ctx, "shared-client-survives", messaging.ChannelOptions{}); err != nil {
				t.Fatalf("SDK teardown closed the shared client: %v", err)
			}
			if s.History().Len() != 0 || len(s.Tasks()) != 0 {
				t.Fatal("canceled manual delivery retained history or admitted a task")
			}
		})
	}
}
