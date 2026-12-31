package delivery_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/tfukaza/zenloop/sdk/tracing"

	"github.com/tfukaza/zenloop/sdk/tool/tooltest"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"

	"github.com/tfukaza/zenloop/sdk/internal/integration/testkit"
)

func TestDeliverPendingCommitsOneBatchWithoutStartingTask(t *testing.T) {
	ctx := testkit.DeliveryContext(t)
	broker := testkit.LifecycleBroker(t)
	sender := testkit.DeliverySender(t, broker)
	s := testkit.NewDeliverySession(t, nil, sdk.SessionConfig{Messaging: broker, WorkQueue: sdk.WorkQueueConfig{
		DisableIdleWakeup: true, Limits: sdk.WorkQueueLimits{MaxMessages: 2},
	}})
	var receipts []messaging.Receipt
	for _, body := range []string{"one", "two", "three"} {
		receipts = append(receipts, testkit.PublishDelivery(t, sender, s, body, messaging.Normal))
	}
	pending, err := s.PeekMessages(ctx, messaging.ReadOptions{MaxMessages: 2, MaxBytes: 1024})
	if err != nil || len(pending) != 2 || pending[0].ID != receipts[0].MessageID || pending[1].ID != receipts[1].MessageID {
		t.Fatalf("initial bounded inspection: %+v %v", pending, err)
	}
	if n, err := s.DeliverPending(ctx); err != nil || n != 2 {
		t.Fatalf("first batch: count=%d err=%v", n, err)
	}
	want := testkit.DeliveryText(receipts[0], sender, "one") + testkit.DeliveryText(receipts[1], sender, "two")
	if got := s.History(); got.Len() != 1 || got.At(0).Role() != model.User || got.At(0).Text() != want {
		t.Fatalf("first retained batch: %+v, want %q", got, want)
	}
	pending, err = s.PeekMessages(ctx, messaging.ReadOptions{MaxMessages: 2, MaxBytes: 1024})
	if err != nil || len(pending) != 1 || pending[0].ID != receipts[2].MessageID {
		t.Fatalf("unconsumed tail: %+v %v", pending, err)
	}
	if n, err := s.DeliverPending(ctx); err != nil || n != 1 {
		t.Fatalf("second batch: count=%d err=%v", n, err)
	}
	if n, err := s.DeliverPending(ctx); err != nil || n != 0 {
		t.Fatalf("empty batch: count=%d err=%v", n, err)
	}
	if got := s.History(); got.Len() != 2 || got.At(1).Text() != testkit.DeliveryText(receipts[2], sender, "three") {
		t.Fatalf("second retained batch: %+v", got)
	}
	if err := s.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Wait(ctx); !errors.Is(err, sdk.ErrNotStarted) {
		t.Fatalf("manual delivery admitted a task: %v", err)
	}
}

func TestDeliveryLimitsAreSeparateFromLocalOperationLimits(t *testing.T) {
	ctx := testkit.DeliveryContext(t)
	broker := testkit.LifecycleBroker(t)
	sender := testkit.DeliverySender(t, broker)
	s := testkit.NewDeliverySession(t, nil, sdk.SessionConfig{Messaging: broker,
		QueueLimits: sdk.QueueLimits{MaxBytes: 4, BatchSize: 1},
		WorkQueue:   sdk.WorkQueueConfig{DisableIdleWakeup: true, Limits: sdk.WorkQueueLimits{MaxMessages: 2, MaxBytes: 16, MaxRenderedBytes: 1024}},
	})
	for _, body := range []string{"12345678", "abcdefgh"} {
		testkit.PublishDelivery(t, sender, s, body, messaging.Normal)
	}
	if n, err := s.DeliverPending(ctx); n != 2 || err != nil {
		t.Fatalf("broker batch inherited local operation bounds: %d %v", n, err)
	}
	text := "12345"
	if h, err := s.Submit(ctx, sdk.Operation{Input: &sdk.UserMessage{Text: text}}); h != nil || !errors.Is(err, messaging.ErrFull) {
		t.Fatalf("local operation lost its own byte bound: %v %v", h, err)
	}
}

func TestDeliveryDefaultsAndConstructionValidation(t *testing.T) {
	ctx := testkit.DeliveryContext(t)
	broker := testkit.LifecycleBroker(t)
	sender := testkit.DeliverySender(t, broker)
	var got sdk.WorkQueueLimits
	s := testkit.NewDeliverySession(t, &sdk.Agent{Callbacks: sdk.AgentCallbacks{ShouldDeliver: func(c sdk.DeliveryContext) (bool, error) { got = c.Limits; return false, nil }}}, sdk.SessionConfig{Messaging: broker, WorkQueue: sdk.WorkQueueConfig{DisableIdleWakeup: true}})
	testkit.PublishDelivery(t, sender, s, "pending", messaging.Normal)
	if n, err := s.DeliverPending(ctx); n != 0 || err != nil {
		t.Fatalf("deferred default batch: %d %v", n, err)
	}
	if got != (sdk.WorkQueueLimits{MaxMessages: 32, MaxBytes: 4 << 20, MaxRenderedBytes: 4 << 20}) {
		t.Fatalf("resolved defaults: %+v", got)
	}
	for _, limits := range []sdk.WorkQueueLimits{{MaxMessages: -1}, {MaxBytes: -1}, {MaxRenderedBytes: -1}} {
		t.Run(fmt.Sprint(limits), func(t *testing.T) {
			bad, err := sdk.NewSession(t.Context(), &sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) {
				t.Error("invalid config inferred")
				return testkit.Completion("unexpected"), nil
			})}}, sdk.SessionConfig{WorkingDir: t.TempDir(),

				WorkQueue: sdk.WorkQueueConfig{Limits: limits}})
			if bad != nil {
				_ = bad.Close(context.Background())
				t.Fatal("negative delivery bound accepted")
			}
			var configErr *sdk.ConfigError
			if !errors.As(err, &configErr) {
				t.Fatalf("negative bound error: %v", err)
			}
		})
	}
}

func TestDeliveryCallbacksReceiveIndependentSnapshots(t *testing.T) {
	ctx := testkit.DeliveryContext(t)
	broker := testkit.LifecycleBroker(t)
	sender := testkit.DeliverySender(t, broker)
	var before sdk.DeliveryContext
	var formatted sdk.DeliveryContext
	var receipt messaging.Receipt
	cfg := sdk.WorkQueueConfig{DisableIdleWakeup: true, Limits: sdk.WorkQueueLimits{MaxMessages: 1}}
	callbacks := sdk.AgentCallbacks{
		ShouldDeliver: func(c sdk.DeliveryContext) (bool, error) {
			before = c
			if c.Reason != sdk.ExplicitDelivery || c.Agent == nil || c.Agent.Session == nil || len(c.Messages) != 1 || c.Messages[0].ID != receipt.MessageID {
				t.Errorf("before context: %+v", c)
			}
			c.Agent.Name = "changed"
			c.Agent.Session.ID = "changed"
			c.Messages[0] = messaging.Message{ID: "changed", From: "changed", Queue: "changed", Body: "changed"}
			return sdk.DefaultShouldDeliver(c)
		},
		FormatDelivery: func(c sdk.DeliveryContext) (string, error) {
			formatted = c
			if c.Agent.Name == "changed" || c.Agent.Session.ID == "changed" || len(c.Messages) != 1 || c.Messages[0].ID != receipt.MessageID || c.Messages[0].Body != "original" {
				t.Errorf("formatter inherited callback mutation: %+v", c)
			}
			text, err := sdk.DefaultFormatDelivery(c)
			c.Messages[0].Body = "formatter-owned mutation"
			return text, err
		},
	}
	s := testkit.NewDeliverySession(t, &sdk.Agent{Callbacks: callbacks}, sdk.SessionConfig{Messaging: broker, WorkQueue: cfg})
	cfg.Limits.MaxRenderedBytes = 1
	receipt = testkit.PublishDelivery(t, sender, s, "original", messaging.Normal)
	if n, err := s.DeliverPending(ctx); n != 1 || err != nil {
		t.Fatalf("snapshot delivery: %d %v", n, err)
	}
	before.Messages[0].Body, formatted.Messages[0].Body = "late before", "late formatter"
	if history := s.History(); history.Len() != 1 || history.At(0).Text() != testkit.DeliveryText(receipt, sender, "original") {
		t.Fatalf("snapshot mutation escaped: %+v", history)
	}
}

func TestDeliveryDeferAndCallbackFailuresRetainMessages(t *testing.T) {
	for _, mode := range []string{"defer", "before error", "format error", "empty", "over limit"} {
		t.Run(mode, func(t *testing.T) {
			ctx := testkit.DeliveryContext(t)
			broker := testkit.LifecycleBroker(t)
			sender := testkit.DeliverySender(t, broker)
			failure := errors.New("callback rejected batch")
			var allow atomic.Bool
			var formats atomic.Int32
			s := testkit.NewDeliverySession(t,

				&sdk.Agent{Callbacks: sdk.AgentCallbacks{
					ShouldDeliver: func(c sdk.DeliveryContext) (bool, error) {
						if !allow.Load() && mode == "before error" {
							return false, failure
						}
						return allow.Load() || mode != "defer", nil
					},
					FormatDelivery: func(c sdk.DeliveryContext) (string, error) {
						formats.Add(1)
						if !allow.Load() {
							switch mode {
							case "format error":
								return "", failure
							case "empty":
								return "", nil
							case "over limit":
								return strings.Repeat("s", 257), nil
							}
						}
						return sdk.DefaultFormatDelivery(c)
					},
				}}, sdk.SessionConfig{Messaging: broker, WorkQueue: sdk.WorkQueueConfig{DisableIdleWakeup: true,
					Limits: sdk.WorkQueueLimits{MaxRenderedBytes: 256},
				},
				})
			receipt := testkit.PublishDelivery(t, sender, s, "retain", messaging.Normal)
			n, err := s.DeliverPending(ctx)
			if n != 0 || mode == "defer" && err != nil || mode != "defer" && err == nil {
				t.Fatalf("first delivery: %d %v", n, err)
			}
			if strings.HasSuffix(mode, "error") && !errors.Is(err, failure) {
				t.Fatalf("callback error identity lost: %v", err)
			}
			if mode == "over limit" && !errors.Is(err, messaging.ErrTooLarge) {
				t.Fatalf("rendered bound error: %v", err)
			}
			if (mode == "defer" || mode == "before error") && formats.Load() != 0 {
				t.Fatal("formatter called for rejected batch")
			}
			pending, err := s.PeekMessages(ctx, messaging.ReadOptions{MaxMessages: 1, MaxBytes: 1024})
			if err != nil || len(pending) != 1 || pending[0].ID != receipt.MessageID || pending[0].Body != "retain" || s.History().Len() != 0 {
				t.Fatalf("rejected batch changed state: %+v %v", pending, err)
			}
			allow.Store(true)
			if n, err := s.DeliverPending(ctx); n != 1 || err != nil {
				t.Fatalf("explicit reconsideration: %d %v", n, err)
			}
			if history := s.History(); history.Len() != 1 || history.At(0).Text() != testkit.DeliveryText(receipt, sender, "retain") {
				t.Fatalf("reconsidered batch: %+v", history)
			}
		})
	}
}

func TestDeliverPendingBusyAndCancellationOwnReservation(t *testing.T) {
	ctx := testkit.DeliveryContext(t)
	broker := testkit.LifecycleBroker(t)
	sender := testkit.DeliverySender(t, broker)
	entered := make(chan struct{})
	var canceled atomic.Bool
	s := testkit.NewDeliverySession(t, &sdk.Agent{Callbacks: sdk.AgentCallbacks{ShouldDeliver: func(c sdk.DeliveryContext) (bool, error) {
		close(entered)
		<-c.Done()
		canceled.Store(true)
		return false, c.Err()
	}}}, sdk.SessionConfig{Messaging: broker, WorkQueue: sdk.WorkQueueConfig{DisableIdleWakeup: true}})
	testkit.PublishDelivery(t, sender, s, "retain", messaging.Normal)
	manualCtx, cancel := context.WithCancel(ctx)
	t.Cleanup(cancel)
	done := make(chan error, 1)
	go func() { _, err := s.DeliverPending(manualCtx); done <- err }()
	testkit.AwaitSignal(t, entered, "manual delivery hook")
	if n, err := s.DeliverPending(ctx); n != 0 || !errors.Is(err, sdk.ErrBusy) {
		t.Fatalf("overlapping manual delivery: %d %v", n, err)
	}
	if err := s.Start("conflict"); !errors.Is(err, sdk.ErrBusy) {
		t.Fatalf("start during manual delivery: %v", err)
	}
	if err := s.EditContext(ctx, func(sdk.ContextEditContext) error { return nil }); !errors.Is(err, sdk.ErrBusy) {
		t.Fatalf("edit during manual delivery: %v", err)
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) || !canceled.Load() {
			t.Fatalf("manual cancellation: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("manual delivery failed to observe cancellation")
	}
	pending, err := s.PeekMessages(ctx, messaging.ReadOptions{MaxMessages: 1, MaxBytes: 1024})
	if err != nil || len(pending) != 1 || s.History().Len() != 0 {
		t.Fatalf("canceled delivery state: %+v %v", pending, err)
	}
	if _, err := s.Wait(ctx); !errors.Is(err, sdk.ErrNotStarted) {
		t.Fatalf("canceled delivery admitted a task: %v", err)
	}
}

func TestManualDeliveryJoinedBySessionCloseAndAgentDelete(t *testing.T) {
	for _, operation := range []string{"close", "delete"} {
		t.Run(operation, func(t *testing.T) {
			ctx := testkit.DeliveryContext(t)
			broker := testkit.LifecycleBroker(t)
			sender := testkit.DeliverySender(t, broker)
			entered, canceled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
			var unblock sync.Once
			defer unblock.Do(func() { close(release) })
			s := testkit.NewDeliverySession(t, &sdk.Agent{Callbacks: sdk.AgentCallbacks{ShouldDeliver: func(c sdk.DeliveryContext) (bool, error) {
				close(entered)
				<-c.Done()
				close(canceled)
				<-release
				return false, c.Err()
			}}}, sdk.SessionConfig{Messaging: broker, WorkQueue: sdk.WorkQueueConfig{DisableIdleWakeup: true}})
			testkit.PublishDelivery(t, sender, s, "pending", messaging.Normal)
			manualDone := make(chan error, 1)
			go func() { _, err := s.DeliverPending(ctx); manualDone <- err }()
			testkit.AwaitSignal(t, entered, "manual hook")
			closeDone := make(chan error, 1)
			go func() {
				if operation == "close" {
					closeDone <- s.Close(ctx)
				} else {
					closeDone <- s.Delete(ctx)
				}
			}()
			testkit.AwaitSignal(t, canceled, "lifetime cancellation")
			select {
			case err := <-closeDone:
				t.Fatalf("teardown failed to join callback: %v", err)
			default:
			}
			unblock.Do(func() { close(release) })
			select {
			case <-manualDone:
			case <-ctx.Done():
				t.Fatal("manual delivery did not exit")
			}
			select {
			case err := <-closeDone:
				if err != nil {
					t.Fatal(err)
				}
			case <-ctx.Done():
				t.Fatal("teardown did not join")
			}
			other, err := broker.Register(ctx, "still-open")
			if err != nil || other == nil {
				t.Fatalf("session closed shared broker: %v", err)
			}
		})
	}
}

func TestPostSaveBrokerFailureFencesRetryAndReportsCommittedCount(t *testing.T) {
	ctx := testkit.DeliveryContext(t)
	broker := testkit.LifecycleBroker(t)
	sender := testkit.DeliverySender(t, broker)
	failure := errors.New("consume finalization outcome unknown")
	var observed sdk.DeliveryResultContext
	hooks := &testkit.InboxHooks{}
	s := testkit.NewDeliverySession(t, &sdk.Agent{Callbacks: sdk.AgentCallbacks{AfterDelivery: []sdk.AfterDeliveryCallback{func(c sdk.DeliveryResultContext) { observed = c }}}}, sdk.SessionConfig{Messaging: testkit.HookedBroker{Broker: broker, Hooks: hooks}, WorkQueue: sdk.WorkQueueConfig{DisableIdleWakeup: true}})
	hooks.FailAfterSave(s.ID(), failure)
	receipt := testkit.PublishDelivery(t, sender, s, "saved-once", messaging.Normal)
	if n, err := s.DeliverPending(ctx); n != 1 || !errors.Is(err, failure) {
		t.Fatalf("post-save outcome: count=%d err=%v", n, err)
	}
	if observed.Disposition != sdk.DeliveryFailed || observed.SavedMessages != 1 || !errors.Is(observed.Err, failure) {
		t.Fatalf("post-save observer: %+v", observed)
	}
	want := []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: testkit.DeliveryText(receipt, sender, "saved-once")})}
	if got := s.History(); !reflect.DeepEqual(got, model.NewList(want)) {
		t.Fatalf("saved history changed after finalize error: %+v", got)
	}
	if n, err := s.DeliverPending(ctx); n != 0 || !errors.Is(err, sdk.ErrAgentFailed) {
		t.Fatalf("retry not fenced: %d %v", n, err)
	}
	if err := s.Start("retry"); !errors.Is(err, sdk.ErrAgentFailed) {
		t.Fatalf("task retry not fenced: %v", err)
	}
}

// With error content capture enabled, a failed delivery's trace event records
// the error text beside its outcome word.
func TestDeliveryEventCapturesErrorText(t *testing.T) {
	ctx := testkit.DeliveryContext(t)
	broker := testkit.LifecycleBroker(t)
	sender := testkit.DeliverySender(t, broker)
	failure := errors.New("consume finalization outcome unknown")
	var mu sync.Mutex
	var committed []tracing.Event
	processor := &testkit.EventProcessor{Callbacks: []func(testkit.TraceObservation){func(o testkit.TraceObservation) {
		if o.Event.Kind == tracing.EventDeliveryCommitted {
			mu.Lock()
			defer mu.Unlock()
			committed = append(committed, o.Event)
		}
	}}}
	provider, err := tracing.NewProvider(tracing.Config{Content: tracing.ContentConfig{Errors: true}, Processors: []tracing.Processor{processor}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })
	hooks := &testkit.InboxHooks{}
	s := testkit.NewDeliverySession(t, nil, sdk.SessionConfig{Messaging: testkit.HookedBroker{Broker: broker, Hooks: hooks}, WorkQueue: sdk.WorkQueueConfig{DisableIdleWakeup: true}}, provider)
	hooks.FailAfterSave(s.ID(), failure)
	testkit.PublishDelivery(t, sender, s, "saved-once", messaging.Normal)
	_, deliverErr := s.DeliverPending(ctx)
	if !errors.Is(deliverErr, failure) {
		t.Fatalf("delivery error: %v", deliverErr)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(committed) != 1 {
		t.Fatalf("delivery events: %+v", committed)
	}
	attrs := committed[0].Attributes
	if attrs["outcome"] != tracing.Outcome(deliverErr) || attrs[tracing.ContentAttributePrefix+tracing.ContentError] != deliverErr.Error() {
		t.Fatalf("delivery event attributes: outcome=%q error=%q, want %q and %q", attrs["outcome"], attrs[tracing.ContentAttributePrefix+tracing.ContentError], tracing.Outcome(deliverErr), deliverErr.Error())
	}
}

func TestCanceledTaskDoesNotClearPostSaveBrokerFailure(t *testing.T) {
	ctx := testkit.DeliveryContext(t)
	broker := testkit.LifecycleBroker(t)
	sender := testkit.DeliverySender(t, broker)
	failure := errors.New("finalization failed after cancellation")
	entered := make(chan struct{})
	hooks := &testkit.InboxHooks{}
	s := testkit.NewDeliverySession(t, nil, sdk.SessionConfig{Messaging: testkit.HookedBroker{Broker: broker, Hooks: hooks}, WorkQueue: sdk.WorkQueueConfig{DisableIdleWakeup: true}})
	hooks.FailAfterSave(s.ID(), failure)
	hooks.OnAfterSave(s.ID(), func(c context.Context) {
		close(entered)
		<-c.Done()
	})
	receipt := testkit.PublishDelivery(t, sender, s, "saved-before-cancel", messaging.Normal)
	if err := s.Start("begin"); err != nil {
		t.Fatal(err)
	}
	testkit.AwaitSignal(t, entered, "post-save cancellation gate")
	s.Stop()
	if _, err := s.Wait(ctx); err == nil {
		t.Fatal("canceled failed task returned success")
	}
	if err := s.Start("retry"); !errors.Is(err, sdk.ErrAgentFailed) {
		t.Fatalf("cancellation cleared failed fence: %v", err)
	}
	if _, err := s.DeliverPending(ctx); !errors.Is(err, sdk.ErrAgentFailed) {
		t.Fatalf("manual retry after cancellation: %v", err)
	}
	joined := testkit.HistoryText(s.History())
	if strings.Count(joined, string(receipt.MessageID)) != 1 {
		t.Fatalf("saved message duplicated or lost: %s", joined)
	}
}

func TestHostMessagingOperationsJoinLifetimeCancellation(t *testing.T) {
	for _, operation := range []string{"publish", "subscribe"} {
		for _, teardown := range []string{"close", "delete"} {
			t.Run(operation+"/"+teardown, func(t *testing.T) {
				ctx := testkit.DeliveryContext(t)
				base := testkit.LifecycleBroker(t)
				entered, canceled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
				var unblock sync.Once
				defer unblock.Do(func() { close(release) })
				broker := deliveryHostGateBroker{Broker: base, entered: entered, canceled: canceled, release: release, operation: operation}
				s := testkit.NewDeliverySession(t, nil, sdk.SessionConfig{Messaging: broker, WorkQueue: sdk.WorkQueueConfig{DisableIdleWakeup: true}})
				other, err := base.Register(ctx, "other")
				if err != nil {
					t.Fatal(err)
				}
				operationDone := make(chan error, 1)
				go func() {
					if operation == "publish" {
						_, err := s.Send(ctx, other.ID(), messaging.Outgoing{Body: "work"})
						operationDone <- err
					} else {
						_, err := s.Subscribe(ctx, "team", messaging.ChannelOptions{})
						operationDone <- err
					}
				}()
				testkit.AwaitSignal(t, entered, "host operation")
				closed := make(chan error, 1)
				go func() {
					if teardown == "close" {
						closed <- s.Close(ctx)
					} else {
						closed <- s.Delete(ctx)
					}
				}()
				testkit.AwaitSignal(t, canceled, "host operation lifetime cancellation")
				select {
				case err := <-closed:
					t.Fatalf("teardown escaped callback: %v", err)
				default:
				}
				unblock.Do(func() { close(release) })
				select {
				case err := <-operationDone:
					if !errors.Is(err, context.Canceled) {
						t.Fatalf("host cancellation: %v", err)
					}
				case <-ctx.Done():
					t.Fatal("host operation did not finish")
				}
				select {
				case err := <-closed:
					if err != nil {
						t.Fatal(err)
					}
				case <-ctx.Done():
					t.Fatal("teardown did not join host operation")
				}
				if _, err := other.CreateChannel(ctx, "shared-still-open", messaging.ChannelOptions{}); err != nil {
					t.Fatalf("shared broker closed: %v", err)
				}
			})
		}
	}
}

type deliveryHostGateBroker struct {
	messaging.Broker
	entered, canceled, release chan struct{}
	operation                  string
}

func (b deliveryHostGateBroker) Register(ctx context.Context, id string) (messaging.Agent, error) {
	a, err := b.Broker.Register(ctx, id)
	if err != nil {
		return nil, err
	}
	return deliveryHostGateAgent{Agent: a, gate: b}, nil
}

type deliveryHostGateAgent struct {
	messaging.Agent
	gate deliveryHostGateBroker
}

func (a deliveryHostGateAgent) wait(ctx context.Context) error {
	close(a.gate.entered)
	<-ctx.Done()
	close(a.gate.canceled)
	<-a.gate.release
	return ctx.Err()
}
func (a deliveryHostGateAgent) Send(ctx context.Context, recipientID string, out messaging.Outgoing) (messaging.Receipt, error) {
	if a.gate.operation == "publish" {
		return messaging.Receipt{}, a.wait(ctx)
	}
	return a.Agent.Send(ctx, recipientID, out)
}
func (a deliveryHostGateAgent) Subscribe(ctx context.Context, name string, opts messaging.ChannelOptions) (messaging.QueueID, error) {
	if a.gate.operation == "subscribe" {
		return "", a.wait(ctx)
	}
	return a.Agent.Subscribe(ctx, name, opts)
}

func TestDeliveryBodyBudgetDoesNotSkipOversizedPrefix(t *testing.T) {
	for _, byteLimit := range []int{1, 3} {
		t.Run(fmt.Sprint(byteLimit), func(t *testing.T) {
			ctx := testkit.DeliveryContext(t)
			broker := testkit.LifecycleBroker(t)
			sender := testkit.DeliverySender(t, broker)
			s := testkit.NewDeliverySession(t, nil, sdk.SessionConfig{Messaging: broker, WorkQueue: sdk.WorkQueueConfig{DisableIdleWakeup: true, Limits: sdk.WorkQueueLimits{MaxMessages: 2, MaxBytes: byteLimit}}})
			first := testkit.PublishDelivery(t, sender, s, "ab", messaging.Normal)
			second := testkit.PublishDelivery(t, sender, s, "cd", messaging.Normal)
			if byteLimit == 1 {
				for range 2 {
					if n, err := s.DeliverPending(ctx); n != 0 || !errors.Is(err, messaging.ErrBatchTooSmall) {
						t.Fatalf("oversized prefix skipped or consumed: %d %v", n, err)
					}
				}
				if s.History().Len() != 0 {
					t.Fatal("oversized prefix changed history")
				}
				return
			}
			for _, want := range []string{testkit.DeliveryText(first, sender, "ab"), testkit.DeliveryText(second, sender, "cd")} {
				if n, err := s.DeliverPending(ctx); n != 1 || err != nil {
					t.Fatalf("bounded body batch: %d %v", n, err)
				}
				got := s.History()
				if got.At(got.Len()-1).Text() != want {
					t.Fatalf("FIFO prefix changed: %+v", got)
				}
			}
		})
	}
}

func TestPeekMessagesRejectsBudgetsBeyondSessionDeliveryLimits(t *testing.T) {
	ctx := testkit.DeliveryContext(t)
	broker := testkit.LifecycleBroker(t)
	sender := testkit.DeliverySender(t, broker)
	s := testkit.NewDeliverySession(t, nil, sdk.SessionConfig{Messaging: broker, WorkQueue: sdk.WorkQueueConfig{DisableIdleWakeup: true, Limits: sdk.WorkQueueLimits{MaxMessages: 2, MaxBytes: 16}}})
	receipt := testkit.PublishDelivery(t, sender, s, "pending", messaging.Normal)
	for _, opts := range []messaging.ReadOptions{{MaxMessages: 3, MaxBytes: 16}, {MaxMessages: 2, MaxBytes: 17}, {MaxMessages: 0, MaxBytes: 16}, {MaxMessages: 2, MaxBytes: 0}} {
		if got, err := s.PeekMessages(ctx, opts); len(got) != 0 || !errors.Is(err, messaging.ErrInvalidArgument) {
			t.Fatalf("invalid inspection budget %+v: %+v %v", opts, got, err)
		}
	}
	for range 2 {
		got, err := s.PeekMessages(ctx, messaging.ReadOptions{MaxMessages: 2, MaxBytes: 16})
		if err != nil || len(got) != 1 || got[0].ID != receipt.MessageID {
			t.Fatalf("peek drained or changed message: %+v %v", got, err)
		}
	}
}

func TestMessagingDisabledRejectsExplicitOperations(t *testing.T) {
	ctx := testkit.DeliveryContext(t)
	s := testkit.NewDeliverySession(t, nil, sdk.SessionConfig{})
	if n, err := s.DeliverPending(ctx); n != 0 || !errors.Is(err, messaging.ErrUnsupported) {
		t.Fatalf("disabled delivery: %d %v", n, err)
	}
	if _, err := s.Send(ctx, "missing", messaging.Outgoing{Body: "test"}); !errors.Is(err, messaging.ErrUnsupported) {
		t.Fatalf("disabled publish: %v", err)
	}
	if _, err := s.Subscribe(ctx, "team", messaging.ChannelOptions{}); !errors.Is(err, messaging.ErrUnsupported) {
		t.Fatalf("disabled subscribe: %v", err)
	}
}

func TestDefaultFormatDeliveryHonorsExactPublicByteBudget(t *testing.T) {
	messages := []messaging.Message{{ID: "消息", From: "agent-雪", Queue: "team/α", Body: "山\nsand\r\n"}, {ID: "empty", From: "next", Queue: "other", Body: ""}}
	want := "[Message 消息 from agent-雪 to team/α]\n山\nsand\r\n\n[Message empty from next to other]\n\n"
	for _, limit := range []int{len(want), len(want) - 1} {
		got, err := sdk.DefaultFormatDelivery(sdk.DeliveryContext{Context: t.Context(), Messages: messages, Limits: sdk.WorkQueueLimits{MaxRenderedBytes: limit}})
		if limit == len(want) {
			if err != nil || got != want {
				t.Fatalf("exact byte limit: %q %v", got, err)
			}
		} else if !errors.Is(err, messaging.ErrTooLarge) || got != "" {
			t.Fatalf("one-byte-short limit: %q %v", got, err)
		}
	}
}

// A caller whose context is already canceled gets its own cancellation, and
// the rejected delivery leaves history alone.
func TestDeliverPendingHonorsCanceledCaller(t *testing.T) {
	ctx := testkit.DeliveryContext(t)
	s := testkit.NewDeliverySession(t, nil, sdk.SessionConfig{Messaging: testkit.LifecycleBroker(t), WorkQueue: sdk.WorkQueueConfig{DisableIdleWakeup: true}})
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	before := s.History()
	if n, err := s.DeliverPending(canceled); n != 0 || !errors.Is(err, context.Canceled) {
		t.Fatalf("delivery for a canceled caller: count=%d err=%v", n, err)
	}
	if after := s.History(); !reflect.DeepEqual(before, after) {
		t.Fatalf("rejected delivery changed history: before=%+v after=%+v", before, after)
	}
}

func TestDeliverPendingDoesNotAppendToInvalidToolHistory(t *testing.T) {
	ctx := testkit.DeliveryContext(t)
	broker := testkit.LifecycleBroker(t)
	sender := testkit.DeliverySender(t, broker)
	var calls atomic.Int32
	s := testkit.NewDeliverySession(t, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) {
		switch calls.Add(1) {
		case 1:
			return testkit.Batch(testkit.Call("tool-call", "noop")), nil
		case 2:
			return testkit.Completion("done"), nil
		default:
			t.Error("invalid history inferred")
			return model.Response{}, errors.New("unexpected inference")
		}
	})}, Tools: []tool.Tool{tooltest.Fixture{Spec: testkit.Spec("noop"), Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) { return tool.Text("result"), nil }}}}, sdk.SessionConfig{Messaging: broker, WorkQueue: sdk.WorkQueueConfig{DisableIdleWakeup: true}})
	if err := s.Start("initial"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	var resultID sdk.MessageID
	for _, entry := range s.ContextWindow().All() {
		if entry.Message.Role() == model.Tool {
			resultID = entry.ID
		}
	}
	if resultID == "" {
		t.Fatal("fixture has no tool result to remove")
	}
	if err := s.EditContext(ctx, func(c sdk.ContextEditContext) error { return c.Editor.Remove(resultID) }); err == nil {
		t.Fatal("removing lone tool result did not invalidate history")
	}
	before := s.History()
	receipt := testkit.PublishDelivery(t, sender, s, "preserve-invalid-prefix", messaging.Normal)
	if n, err := s.DeliverPending(ctx); n != 0 || err == nil {
		t.Fatalf("invalid history delivery: %d %v", n, err)
	}
	if after := s.History(); !reflect.DeepEqual(before, after) {
		t.Fatalf("invalid history was modified: before=%+v after=%+v", before, after)
	}
	pending, err := s.PeekMessages(ctx, messaging.ReadOptions{MaxMessages: 1, MaxBytes: 1024})
	if err != nil || len(pending) != 1 || pending[0].ID != receipt.MessageID {
		t.Fatalf("invalid history drained delivery: %+v %v", pending, err)
	}
	if calls.Load() != 2 {
		t.Fatalf("invalid history model calls=%d", calls.Load())
	}
}
