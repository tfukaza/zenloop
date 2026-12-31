package broker_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/messaging"
	messagingtools "github.com/tfukaza/zenloop/sdk/messaging/tools"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tracing"
)

type sdkDeliveryModel func(context.Context, model.Request) (model.Response, error)

func (sdkDeliveryModel) ModelID() string { return "scripted-delivery" }
func (m sdkDeliveryModel) Generate(ctx context.Context, request model.Request) (model.Response, error) {
	return m(ctx, request)
}

func historyText(messages model.List[model.Message]) string {
	var text strings.Builder
	for _, message := range messages.All() {
		text.WriteString(message.Text())
		text.WriteByte('\n')
	}
	return text.String()
}

func deliverySession(t *testing.T, broker messaging.Broker, workQueue sdk.WorkQueueConfig, callbacks sdk.AgentCallbacks, m model.Model, tools ...tool.Tool) *sdk.Session {
	t.Helper()
	s, err := sdk.NewSession(t.Context(),
		&sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}, Tools: tools, Callbacks: callbacks}, sdk.SessionConfig{WorkingDir: t.TempDir(), Messaging: broker, WorkQueue: workQueue})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		if err := s.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	return s
}

func TestSDKRemoteManualDeliveryAndChannelControls(t *testing.T) {
	g := startBroker(t, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	noModel := sdkDeliveryModel(func(context.Context, model.Request) (model.Response, error) {
		t.Error("manual delivery invoked a model")
		return model.Response{}, errors.New("unexpected model call")
	})
	var allow atomic.Bool
	sender := deliverySession(t, g.client(t), sdk.WorkQueueConfig{DisableIdleWakeup: true}, sdk.AgentCallbacks{}, noModel)
	receiver := deliverySession(t, g.client(t), sdk.WorkQueueConfig{DisableIdleWakeup: true}, sdk.AgentCallbacks{
		ShouldDeliver: func(sdk.DeliveryContext) (bool, error) { return allow.Load(), nil },
	}, noModel)
	receipt, err := sender.Send(ctx, receiver.ID(), messaging.Outgoing{Body: "durable direct"})
	if err != nil {
		t.Fatal(err)
	}
	if n, err := receiver.DeliverPending(ctx); n != 0 || err != nil {
		t.Fatalf("remote defer: %d %v", n, err)
	}
	opts := messaging.ReadOptions{MaxMessages: 32, MaxBytes: 4 << 20}
	for range 2 {
		messages, err := receiver.PeekMessages(ctx, opts)
		if err != nil || len(messages) != 1 || messages[0].ID != receipt.MessageID || messages[0].From != sender.ID() {
			t.Fatalf("remote peek lost original: %+v %v", messages, err)
		}
	}
	allow.Store(true)
	if n, err := receiver.DeliverPending(ctx); n != 1 || err != nil {
		t.Fatalf("remote manual insertion: %d %v", n, err)
	}
	if got := receiver.History(); got.Len() != 1 || !strings.Contains(got.At(0).Text(), string(receipt.MessageID)) || !strings.Contains(got.At(0).Text(), "durable direct") {
		t.Fatalf("remote retained history: %+v", got)
	}
	queue, err := sender.CreateChannel(ctx, "team", messaging.ChannelOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if joined, err := receiver.Subscribe(ctx, "team", messaging.ChannelOptions{}); joined != queue || err != nil {
		t.Fatalf("remote subscription: %q %v", joined, err)
	}
	if _, err := sender.Publish(ctx, queue, messaging.Outgoing{Body: "unread broadcast"}); err != nil {
		t.Fatal(err)
	}
	if err := receiver.DeleteChannel(ctx, queue, messaging.DeleteChannelOptions{}); !errors.Is(err, messaging.ErrDenied) {
		t.Fatalf("remote nonowner deletion: %v", err)
	}
	if err := sender.DeleteChannel(ctx, queue, messaging.DeleteChannelOptions{}); !errors.Is(err, messaging.ErrNotEmpty) {
		t.Fatalf("remote unread deletion: %v", err)
	}
	if err := sender.DeleteChannel(ctx, queue, messaging.DeleteChannelOptions{Discard: true}); err != nil {
		t.Fatal(err)
	}
	if messages, err := receiver.PeekMessages(ctx, opts); err != nil || len(messages) != 0 {
		t.Fatalf("discard left pending: %+v %v", messages, err)
	}
	if sender.History().Len() != 0 || receiver.History().Len() != 1 || receiver.Snapshot().State != sdk.AgentUnassigned {
		t.Fatal("broker operations changed unrelated history or created a task")
	}
}

func TestSDKRemoteWakePolicyAndBoundToolIdentity(t *testing.T) {
	g := startBroker(t, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	var allow atomic.Bool
	var receiverCalls atomic.Int32
	suppressed := make(chan struct{}, 2)
	requests := make(chan model.Request, 2)
	receiver := deliverySession(t, g.client(t), sdk.WorkQueueConfig{}, sdk.AgentCallbacks{
		ShouldWake: func(c sdk.DeliveryContext) (bool, error) {
			if !allow.Load() {
				select {
				case suppressed <- struct{}{}:
				default:
				}
				return false, nil
			}
			return sdk.DefaultShouldWake(c)
		},
	}, sdkDeliveryModel(func(_ context.Context, request model.Request) (model.Response, error) {
		if receiverCalls.Add(1) != 1 {
			return model.Response{}, errors.New("unexpected duplicate receiver inference")
		}
		requests <- request
		return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "received"}), StopReason: model.Complete}, nil
	}))
	var calls atomic.Int32
	sender := deliverySession(t, g.client(t), sdk.WorkQueueConfig{DisableIdleWakeup: true}, sdk.AgentCallbacks{}, sdkDeliveryModel(func(_ context.Context, request model.Request) (model.Response, error) {
		switch calls.Add(1) {
		case 1:
			if request.Tools().Len() != 1 || request.Tools().At(0).Name() != "send_dm" {
				return model.Response{}, fmt.Errorf("unexpected exposed tools: %+v", request.Tools())
			}
			return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "publish-call", Name: "send_dm", Arguments: []byte(fmt.Sprintf(`{"agent_id":%q,"body":"first"}`, receiver.ID()))})}}), StopReason: model.ToolCalls}, nil
		case 2:
			last := request.Messages().At(request.Messages().Len() - 1)
			if last.ToolResults().Len() != 1 || last.ToolResults().At(0).HasError() {
				return model.Response{}, fmt.Errorf("publication failed: %+v", last)
			}
			return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "sent"}), StopReason: model.Complete}, nil
		default:
			return model.Response{}, errors.New("unexpected sender inference")
		}
	}), messagingtools.SendDM{})
	err := sender.Start("publish once")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sender.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-suppressed:
	case <-ctx.Done():
		t.Fatal("remote policy did not observe publication")
	}
	if err := receiver.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	messages, err := receiver.PeekMessages(ctx, messaging.ReadOptions{MaxMessages: 2, MaxBytes: 1024})
	if err != nil || len(messages) != 1 || messages[0].From != sender.ID() || receiver.Snapshot().State != sdk.AgentUnassigned {
		t.Fatalf("remote tool identity/suppression: %+v %v", messages, err)
	}
	allow.Store(true)
	second, err := sender.Send(ctx, receiver.ID(), messaging.Outgoing{Body: "second"})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case request := <-requests:
		text := historyText(request.Messages())
		if strings.Count(text, string(messages[0].ID)) != 1 || strings.Count(text, string(second.MessageID)) != 1 || !strings.Contains(text, "first") || !strings.Contains(text, "second") {
			t.Fatalf("remote wake lost/duplicated input: %+v", request.Messages())
		}
	case <-ctx.Done():
		t.Fatal("remote wake was lost")
	}
	if err := receiver.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if receiver.Snapshot().State == sdk.AgentUnassigned {
		t.Fatalf("remote wake status %s", receiver.Snapshot().State)
	}
}

func TestSDKManualDeliveryTeardownJoinsRemoteAbort(t *testing.T) {
	for _, operation := range []string{"close", "delete"} {
		t.Run(operation, func(t *testing.T) {
			g := startBroker(t, nil)
			proxy := newFaultProxy(t, g)
			client := remoteClient(t, proxy.socket, g.cfg.Namespace)
			other := registered(t, client, "other")
			producer := registered(t, g.client(t), "producer")
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			entered := make(chan struct{})
			s := deliverySession(t, client, sdk.WorkQueueConfig{DisableIdleWakeup: true}, sdk.AgentCallbacks{
				ShouldDeliver: func(c sdk.DeliveryContext) (bool, error) {
					close(entered)
					<-c.Done()
					return false, c.Err()
				},
			}, sdkDeliveryModel(func(context.Context, model.Request) (model.Response, error) {
				t.Error("manual delivery teardown invoked a model")
				return model.Response{}, errors.New("unexpected inference")
			}))
			sent(t, producer, s.ID(), "must not enter history", messaging.Normal)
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
			if _, err := producer.Send(ctx, s.ID(), messaging.Outgoing{Body: "late"}); !errors.Is(err, messaging.ErrUnregistered) {
				t.Fatalf("SDK teardown left its inbox registered: %v", err)
			}
			if _, err := other.CreateChannel(ctx, "shared-client-survives", messaging.ChannelOptions{}); err != nil {
				t.Fatalf("SDK teardown closed the shared client: %v", err)
			}
			if s.History().Len() != 0 || s.Snapshot().State != sdk.AgentUnassigned {
				t.Fatal("canceled manual delivery retained history or admitted a task")
			}
		})
	}
}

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
				receipt = sent(t, sender, receiver.ID(), "first", messaging.Normal)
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
			next := sent(t, sender, receiver.ID(), "next real publication", messaging.Normal)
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
			WorkQueue: sdk.WorkQueueConfig{DisableIdleWakeup: true},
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
	sent(t, producer, sibling.ID(), "sibling pending", messaging.Normal)
	awaitArrival(t, ctx, siblingArrivals)
	var allow atomic.Bool
	var decisions, calls atomic.Int32
	decided := make(chan struct{}, 8)
	requests := make(chan model.Request, 1)
	initialRead := make(chan struct{})
	observed := initialReadBroker{Broker: shared, done: initialRead}
	receiver := deliverySession(t, observed, sdk.WorkQueueConfig{}, sdk.AgentCallbacks{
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
	first := sent(t, producer, receiver.ID(), "first deferred", messaging.Normal)
	awaitArrival(t, ctx, decided)
	assertArrivalQuiet(t, ctx, decided)
	if receiver.Snapshot().State != sdk.AgentUnassigned || receiver.History().Len() != 0 || calls.Load() != 0 {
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
	second := sent(t, producer, receiver.ID(), "second permitted", messaging.Normal)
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
	if decisions.Load() != 2 || calls.Load() != 1 || receiver.Snapshot().State == sdk.AgentUnassigned {
		t.Fatalf("unexpected post-arrival work: decisions=%d calls=%d status=%s", decisions.Load(), calls.Load(), receiver.Snapshot().State)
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
