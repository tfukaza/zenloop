package messagingwire_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	wire "github.com/tfukaza/zenloop/internal/messagingwire"
)

func BenchmarkWire(b *testing.B) {
	for _, size := range []int{1024, 16384} {
		body := []byte(strings.Repeat("x", size))
		b.Run(fmt.Sprintf("request/%d", size), func(b *testing.B) {
			request := wire.Request{Kind: "publish", AgentID: []byte("sender"), Outgoing: wire.Outgoing{Body: body}}
			b.ReportAllocs()
			for b.Loop() {
				if _, err := json.Marshal(request); err != nil {
					b.Fatal(err)
				}
			}
		})
		for _, count := range []int{1, 32} {
			response := wire.Response{Messages: make([]wire.Message, count)}
			for i := range response.Messages {
				response.Messages[i] = wire.Message{ID: "message", From: []byte("sender"), Queue: "inbox", Body: body}
			}
			data, err := json.Marshal(response)
			if err != nil {
				b.Fatal(err)
			}
			b.Run(fmt.Sprintf("response/%d/%d/encode", count, size), func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					if _, err := json.Marshal(response); err != nil {
						b.Fatal(err)
					}
				}
			})
			b.Run(fmt.Sprintf("response/%d/%d/decode", count, size), func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					var got wire.Response
					if err := json.Unmarshal(data, &got); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}
