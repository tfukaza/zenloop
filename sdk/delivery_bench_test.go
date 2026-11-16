package sdk

import (
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk/messaging"
)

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
