package garden_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/messaging"
	messagingtools "github.com/tfukaza/zenloop/sdk/messaging/tools"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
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

func deliverySession(t *testing.T, broker messaging.Broker, delivery sdk.DeliveryConfig, callbacks sdk.AgentCallbacks, m model.Model, tools ...tool.Tool) *sdk.Session {
	t.Helper()
	s, err := sdk.NewSession(t.Context(),
		&sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}, Tools: tools, Callbacks: callbacks}, sdk.SessionConfig{WorkingDir: t.TempDir(), Messaging: broker, Delivery: delivery})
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
	g := startGarden(t, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	noModel := sdkDeliveryModel(func(context.Context, model.Request) (model.Response, error) {
		t.Error("manual delivery invoked a model")
		return model.Response{}, errors.New("unexpected model call")
	})
	var allow atomic.Bool
	sender := deliverySession(t, g.client(t), sdk.DeliveryConfig{DisableIdleWakeup: true}, sdk.AgentCallbacks{}, noModel)
	receiver := deliverySession(t, g.client(t), sdk.DeliveryConfig{DisableIdleWakeup: true}, sdk.AgentCallbacks{
		ShouldDeliver: func(sdk.DeliveryContext) (bool, error) { return allow.Load(), nil },
	}, noModel)
	receipt, err := sender.Publish(ctx, receiver.Inbox(), messaging.Outgoing{Body: "durable direct"})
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
	queue, err := sender.Subscribe(ctx, "team", messaging.ChannelOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if joined, err := receiver.Subscribe(ctx, "team", messaging.ChannelOptions{}); joined != queue || err != nil {
		t.Fatalf("remote subscription: %q %v", joined, err)
	}
	if _, err := sender.Publish(ctx, queue, messaging.Outgoing{Body: "unread broadcast"}); err != nil {
		t.Fatal(err)
	}
	if err := receiver.DeleteQueue(ctx, queue, messaging.DeleteOptions{}); !errors.Is(err, messaging.ErrDenied) {
		t.Fatalf("remote nonowner deletion: %v", err)
	}
	if err := sender.DeleteQueue(ctx, queue, messaging.DeleteOptions{}); !errors.Is(err, messaging.ErrNotEmpty) {
		t.Fatalf("remote unread deletion: %v", err)
	}
	if err := sender.DeleteQueue(ctx, queue, messaging.DeleteOptions{Discard: true}); err != nil {
		t.Fatal(err)
	}
	if messages, err := receiver.PeekMessages(ctx, opts); err != nil || len(messages) != 0 {
		t.Fatalf("discard left pending: %+v %v", messages, err)
	}
	if sender.History().Len() != 0 || receiver.History().Len() != 1 || len(receiver.Tasks()) != 0 {
		t.Fatal("broker operations changed unrelated history or created a task")
	}
}

func TestSDKRemoteWakePolicyAndBoundToolIdentity(t *testing.T) {
	g := startGarden(t, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	var allow atomic.Bool
	var receiverCalls atomic.Int32
	suppressed := make(chan struct{}, 2)
	requests := make(chan model.Request, 2)
	receiver := deliverySession(t, g.client(t), sdk.DeliveryConfig{}, sdk.AgentCallbacks{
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
	sender := deliverySession(t, g.client(t), sdk.DeliveryConfig{DisableIdleWakeup: true}, sdk.AgentCallbacks{}, sdkDeliveryModel(func(_ context.Context, request model.Request) (model.Response, error) {
		switch calls.Add(1) {
		case 1:
			if request.Tools().Len() != 1 || request.Tools().At(0).Name() != "publish" {
				return model.Response{}, fmt.Errorf("unexpected exposed tools: %+v", request.Tools())
			}
			return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "publish-call", Name: "publish", Arguments: []byte(fmt.Sprintf(`{"queue":%q,"body":"first"}`, receiver.Inbox()))})}}), StopReason: model.ToolCalls}, nil
		case 2:
			last := request.Messages().At(request.Messages().Len() - 1)
			if last.ToolResults().Len() != 1 || last.ToolResults().At(0).HasError() {
				return model.Response{}, fmt.Errorf("publication failed: %+v", last)
			}
			return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "sent"}), StopReason: model.Complete}, nil
		default:
			return model.Response{}, errors.New("unexpected sender inference")
		}
	}), messagingtools.Publish{})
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
	if err != nil || len(messages) != 1 || messages[0].From != sender.ID() || len(receiver.Tasks()) != 0 {
		t.Fatalf("remote tool identity/suppression: %+v %v", messages, err)
	}
	allow.Store(true)
	second, err := sender.Publish(ctx, receiver.Inbox(), messaging.Outgoing{Body: "second"})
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
	if len(receiver.Tasks()) != 1 {
		t.Fatalf("remote wake admitted %d tasks", len(receiver.Tasks()))
	}
}
