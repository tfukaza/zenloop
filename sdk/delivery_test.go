package sdk

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/messaging/embedded"
)

func TestFormatDeliveryPreservesContentAndByteLimit(t *testing.T) {
	for _, tc := range []struct {
		name     string
		messages []messaging.Message
		want     string
	}{
		{"single", []messaging.Message{{ID: "message-1", From: "sender", Queue: "inbox", Body: "hello"}},
			"[Message message-1 from sender to inbox]\nhello\n"},
		{"UTF8 and newlines", []messaging.Message{
			{ID: "消息", From: "agent-雪", Queue: "team/α", Body: "山\nsand\r\n"},
			{ID: "empty", From: "next", Queue: "other", Body: ""},
		}, "[Message 消息 from agent-雪 to team/α]\n山\nsand\r\n\n[Message empty from next to other]\n\n"},
		{"opaque identity bytes", []messaging.Message{{ID: "id", From: "agent\xff", Queue: "queue", Body: "bytes\x00"}},
			"[Message id from agent\xff to queue]\nbytes\x00\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := formatDelivery(tc.messages, len(tc.want))
			if err != nil || got != tc.want {
				t.Fatalf("exact-limit output=%q, err=%v, want %q", got, err, tc.want)
			}
			got, err = formatDelivery(tc.messages, len(tc.want)-1)
			if !errors.Is(err, messaging.ErrTooLarge) || got != "" {
				t.Fatalf("over-limit output=%q err=%v", got, err)
			}
		})
	}
}

func TestOversizedFormattedDeliveryRetainsQueueAndHistory(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	broker, err := embedded.New(t.Context(), messaging.Config{Limits: messaging.Limits{
		MaxAgents: 2, MaxChannels: 1, MaxPendingMessages: 2, MaxPendingBytes: 4096,
		MaxInboxMessages: 2, MaxInboxBytes: 4096, MaxMessageBytes: 1024,
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = broker.Close(context.Background()) })
	sender, err := broker.Register(ctx, "sender")
	if err != nil {
		t.Fatal(err)
	}
	session, err := NewSession(t.Context(),

		&Agent{Parameters: agentctx.AgentParameters{Model: noInference{t}}}, SessionConfig{
			WorkingDir: t.TempDir(), Messaging: broker,
			Delivery: DeliveryConfig{DisableIdleWakeup: true, Limits: DeliveryLimits{MaxRenderedBytes: 1024}},
		})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close(context.Background()) })
	body := strings.Repeat("s", 1024)
	receipt, err := sender.Send(ctx, session.ID(), messaging.Outgoing{Body: body})
	if err != nil {
		t.Fatal(err)
	}
	consumed, err := session.DeliverPending(ctx)
	if consumed != 0 || !errors.Is(err, messaging.ErrTooLarge) {
		t.Fatalf("oversized formatted delivery: consumed=%d err=%v", consumed, err)
	}
	if history := session.History(); history.Len() != 0 {
		t.Errorf("failed delivery changed history: %+v", history)
	}
	pending, err := session.PeekMessages(ctx, messaging.ReadOptions{MaxMessages: 2, MaxBytes: 4096})
	if err != nil || len(pending) != 1 || pending[0].ID != receipt.MessageID || pending[0].Body != body {
		t.Errorf("failed delivery lost queue contents: %+v, err=%v", pending, err)
	}
}

func BenchmarkFormatDelivery(b *testing.B) {
	messages := make([]messaging.Message, 32)
	for i := range messages {
		messages[i] = messaging.Message{ID: "message-identifier", From: "sender-identifier", Queue: "queue-identifier", Body: strings.Repeat("x", 16<<10)}
	}
	b.SetBytes(32 * 16 << 10)
	b.ReportAllocs()
	for b.Loop() {
		text, err := formatDelivery(messages, 1<<20)
		if err != nil || len(text) < 32*16<<10 {
			b.Fatalf("delivery formatting failed: bytes=%d err=%v", len(text), err)
		}
	}
}

func TestClaimRemovesQueuedMessageBeforeApplication(t *testing.T) {
	text := "pending"
	handle := &OperationHandle{id: "operation", done: make(chan struct{})}
	s := &sessionRuntime{limits: QueueLimits{BatchSize: 1}}
	a := &Session{session: s, pendingBytes: len(text), pending: []pendingOperation{{operation: Operation{Input: &UserMessage{Text: text}, Urgency: messaging.Normal}, handle: handle, bytes: len(text)}}}
	if len(a.QueuedMessages()) != 1 {
		t.Fatal("pending message absent")
	}
	claimed := a.takeOperations(true)
	if len(claimed) != 1 || len(a.QueuedMessages()) != 0 {
		t.Fatal("claim did not remove queued snapshot")
	}
	select {
	case <-handle.Done():
		t.Fatal("claim incorrectly resolved application handle")
	default:
	}
}
