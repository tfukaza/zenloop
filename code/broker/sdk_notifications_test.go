package broker_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tracing"
)

type notificationProcessor struct {
	tracing.ProcessorBase
	notify func(tracing.Event)
}

func (p notificationProcessor) OnEvent(_ context.Context, e tracing.Event) { p.notify(e) }

func awaitArrival(t *testing.T, ctx context.Context, arrivals <-chan struct{}) {
	t.Helper()
	select {
	case _, ok := <-arrivals:
		if !ok {
			t.Fatal("registration ended while awaiting an arrival")
		}
	case <-ctx.Done():
		t.Fatal("real publication did not notify its recipient")
	}
}

// assertArrivalQuiet checks an elapsed idle-notification contract. The timer is a
// bounded absence assertion, not a settling sleep or a production polling loop.
func assertArrivalQuiet(t *testing.T, ctx context.Context, arrivals <-chan struct{}) {
	t.Helper()
	timer := time.NewTimer(200 * time.Millisecond)
	defer timer.Stop()
	select {
	case _, ok := <-arrivals:
		t.Fatalf("consume release manufactured an arrival notification (registration open=%v)", ok)
	case <-timer.C:
	case <-ctx.Done():
		t.Fatal("notification observation ended before the quiet interval")
	}
}

func TestRemoteConsumeReleaseDoesNotNotifyArrival(t *testing.T) {
	for _, outcome := range []string{"empty", "saved", "handler error"} {
		t.Run(outcome, func(t *testing.T) {
			g := startBroker(t, nil)
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			receiver := registered(t, g.client(t), "receiver")
			sender := registered(t, g.client(t), "sender")
			// Register guarantees one initial check, independent of publications.
			awaitArrival(t, ctx, receiver.Notifications())
			var receipt messaging.Receipt
			if outcome != "empty" {
				receipt = published(t, sender, receiver.Inbox(), "first", messaging.Normal)
				awaitArrival(t, ctx, receiver.Notifications())
			}
			failure := errors.New("save deliberately rejected")
			var saves int
			n, err := receiver.Consume(ctx, messaging.ReadOptions{MaxMessages: 4, MaxBytes: 1024}, func(_ context.Context, messages []messaging.Message) error {
				saves++
				if len(messages) != 1 || messages[0].ID != receipt.MessageID || messages[0].Body != "first" {
					t.Errorf("unexpected reserved batch: %+v", messages)
				}
				if outcome == "handler error" {
					return failure
				}
				return nil
			})
			switch outcome {
			case "empty":
				if err != nil || n != 0 || saves != 0 {
					t.Fatalf("empty consume: count=%d saves=%d err=%v", n, saves, err)
				}
			case "saved":
				if err != nil || n != 1 || saves != 1 {
					t.Fatalf("saved consume: count=%d saves=%d err=%v", n, saves, err)
				}
			case "handler error":
				if !errors.Is(err, failure) || n != 0 || saves != 1 {
					t.Fatalf("rejected consume: count=%d saves=%d err=%v", n, saves, err)
				}
			}
			messages := pending(t, receiver)
			wantPending := 0
			if outcome == "handler error" {
				wantPending = 1
			}
			if len(messages) != wantPending || wantPending == 1 && messages[0].ID != receipt.MessageID {
				t.Fatalf("consume release changed pending state: %+v", messages)
			}
			assertArrivalQuiet(t, ctx, receiver.Notifications())
			next := published(t, sender, receiver.Inbox(), "next real publication", messaging.Normal)
			awaitArrival(t, ctx, receiver.Notifications())
			messages = pending(t, receiver)
			if len(messages) != wantPending+1 || messages[len(messages)-1].ID != next.MessageID {
				t.Fatalf("removing release notifications hid a later arrival: %+v", messages)
			}
		})
	}
}

func TestSDKRemoteDeferredPolicyStaysIdleAcrossSharedClientConsume(t *testing.T) {
	g := startBroker(t, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	shared := g.client(t)
	producer := registered(t, g.client(t), "producer")
	siblingArrivals := make(chan struct{}, 2)
	provider, err := tracing.NewProvider(tracing.Config{Processors: []tracing.Processor{notificationProcessor{notify: func(e tracing.Event) {
		if e.Kind == tracing.EventWakeSuppressed {
			select {
			case siblingArrivals <- struct{}{}:
			default:
			}
		}
	}}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })
	sibling, err := sdk.NewSession(t.Context(),
		&sdk.Agent{
			Parameters: agentctx.AgentParameters{Model: sdkDeliveryModel(func(context.Context, model.Request) (model.Response, error) {
				t.Error("sibling manual insertion invoked a model")
				return model.Response{}, errors.New("unexpected sibling inference")
			})},
		}, sdk.SessionConfig{Tracing: provider, WorkingDir: t.TempDir(), Messaging: shared,
			Delivery: sdk.DeliveryConfig{DisableIdleWakeup: true},
		})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		if err := sibling.Close(closeCtx); err != nil {
			t.Error(err)
		}
	})
	awaitArrival(t, ctx, siblingArrivals)
	published(t, producer, sibling.Inbox(), "sibling pending", messaging.Normal)
	awaitArrival(t, ctx, siblingArrivals)
	var allow atomic.Bool
	var decisions, calls atomic.Int32
	decided := make(chan struct{}, 8)
	requests := make(chan model.Request, 1)
	initialRead := make(chan struct{})
	observed := initialReadBroker{Broker: shared, done: initialRead}
	receiver := deliverySession(t, observed, sdk.DeliveryConfig{}, sdk.AgentCallbacks{
		ShouldDeliver: func(sdk.DeliveryContext) (bool, error) {
			decisions.Add(1)
			select {
			case decided <- struct{}{}:
			default:
			}
			return allow.Load(), nil
		},
	}, sdkDeliveryModel(func(_ context.Context, request model.Request) (model.Response, error) {
		if calls.Add(1) != 1 || !allow.Load() {
			return model.Response{}, errors.New("deferred recipient issued an empty or duplicate task")
		}
		requests <- request
		return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "received"}), StopReason: model.Complete}, nil
	}))
	select {
	case <-initialRead:
	case <-ctx.Done():
		t.Fatal("initial empty inbox check did not finish")
	}
	if decisions.Load() != 0 {
		t.Fatal("empty initial notification invoked delivery policy")
	}
	first := published(t, producer, receiver.Inbox(), "first deferred", messaging.Normal)
	awaitArrival(t, ctx, decided)
	assertArrivalQuiet(t, ctx, decided)
	if len(receiver.Tasks()) != 0 || receiver.History().Len() != 0 || calls.Load() != 0 {
		t.Fatal("deferred remote batch admitted work")
	}
	if n, err := sibling.DeliverPending(ctx); n != 1 || err != nil {
		t.Fatalf("shared-client sibling consume: %d %v", n, err)
	}
	assertArrivalQuiet(t, ctx, decided)
	if decisions.Load() != 1 {
		t.Fatalf("unrelated consume retried deferred policy %d times", decisions.Load())
	}
	allow.Store(true)
	second := published(t, producer, receiver.Inbox(), "second permitted", messaging.Normal)
	select {
	case request := <-requests:
		text := historyText(request.Messages())
		if strings.Count(text, string(first.MessageID)) != 1 || strings.Count(text, string(second.MessageID)) != 1 {
			t.Fatalf("real arrival lost or duplicated retained messages: %+v", request.Messages())
		}
	case <-ctx.Done():
		t.Fatal("real arrival did not reconsider deferred policy")
	}
	awaitArrival(t, ctx, decided)
	if err := receiver.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	assertArrivalQuiet(t, ctx, decided)
	if decisions.Load() != 2 || calls.Load() != 1 || len(receiver.Tasks()) != 1 {
		t.Fatalf("unexpected post-arrival work: decisions=%d calls=%d tasks=%d", decisions.Load(), calls.Load(), len(receiver.Tasks()))
	}
}

// initialReadBroker observes the real backend boundary without simulating its
// reservation behavior, so fixture publications cannot race Register's check.
type initialReadBroker struct {
	messaging.Broker
	done chan struct{}
}

func (b initialReadBroker) Register(ctx context.Context, id string) (messaging.Agent, error) {
	a, err := b.Broker.Register(ctx, id)
	if err != nil {
		return nil, err
	}
	return &initialReadAgent{Agent: a, done: b.done}, nil
}

type initialReadAgent struct {
	messaging.Agent
	done chan struct{}
	once sync.Once
}

func (a *initialReadAgent) Consume(ctx context.Context, opts messaging.ReadOptions, save messaging.Handler) (int, error) {
	n, err := a.Agent.Consume(ctx, opts, save)
	a.once.Do(func() { close(a.done) })
	return n, err
}
