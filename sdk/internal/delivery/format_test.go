package delivery

import (
	"errors"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk/messaging"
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
			got, err := Format(tc.messages, len(tc.want))
			if err != nil || got != tc.want {
				t.Fatalf("exact-limit output=%q, err=%v, want %q", got, err, tc.want)
			}
			got, err = Format(tc.messages, len(tc.want)-1)
			if !errors.Is(err, messaging.ErrTooLarge) || got != "" {
				t.Fatalf("over-limit output=%q err=%v", got, err)
			}
		})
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
		text, err := Format(messages, 1<<20)
		if err != nil || len(text) < 32*16<<10 {
			b.Fatalf("delivery formatting failed: bytes=%d err=%v", len(text), err)
		}
	}
}
