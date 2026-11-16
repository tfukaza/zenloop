package embedded_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/messaging/embedded"
)

// BenchmarkPublishConsume measures warmed broker operations, including broker ID
// generation and ownership copies. Payload construction is outside the timed loop.
func BenchmarkPublishConsume(b *testing.B) {
	for _, size := range []int{1024, 16384} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			broker, err := embedded.New(b.Context(), config())
			if err != nil {
				b.Fatal(err)
			}
			b.Cleanup(func() {
				c, cancel := context.WithTimeout(context.Background(), time.Second)
				defer cancel()
				if err := broker.Close(c); err != nil {
					b.Error(err)
				}
			})
			a, err := broker.Register(b.Context(), "agent")
			if err != nil {
				b.Fatal(err)
			}
			out := messaging.Outgoing{Body: strings.Repeat("x", size)}
			handler := func(context.Context, []messaging.Message) error { return nil }
			cycle := func() {
				if _, err := a.Publish(b.Context(), a.Inbox(), out); err != nil {
					b.Fatal(err)
				}
				if n, err := a.Consume(b.Context(), options(), handler); err != nil || n != 1 {
					b.Fatalf("consume %d %v", n, err)
				}
			}
			cycle()
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				cycle()
			}
		})
	}
}

// BenchmarkEmptyInboxes includes construction, registration and joined teardown.
// B/op is allocation traffic; it is not retained heap or whole-process RSS.
func BenchmarkEmptyInboxes(b *testing.B) {
	for _, count := range []int{1, 32} {
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			cfg := config()
			cfg.Limits.MaxAgents = count
			ids := make([]string, count)
			for i := range ids {
				ids[i] = fmt.Sprint(i)
			}
			b.ReportAllocs()
			for b.Loop() {
				broker, err := embedded.New(b.Context(), cfg)
				if err != nil {
					b.Fatal(err)
				}
				for _, id := range ids {
					if _, err := broker.Register(b.Context(), id); err != nil {
						b.Fatal(err)
					}
				}
				if err := broker.Close(b.Context()); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// BenchmarkBroadcast measures a publication followed by every recipient's save.
// Compare payload-size slopes across fanouts to distinguish bodies from headers.
func BenchmarkBroadcast(b *testing.B) {
	for _, fanout := range []int{1, 8, 32} {
		for _, size := range []int{1024, 16384} {
			b.Run(fmt.Sprintf("recipients=%d/bytes=%d", fanout, size), func(b *testing.B) {
				cfg := config()
				cfg.Limits.MaxAgents = fanout + 1
				broker, err := embedded.New(b.Context(), cfg)
				if err != nil {
					b.Fatal(err)
				}
				b.Cleanup(func() {
					ctx, cancel := context.WithTimeout(context.Background(), time.Second)
					defer cancel()
					if err := broker.Close(ctx); err != nil {
						b.Error(err)
					}
				})
				sender, err := broker.Register(b.Context(), "sender")
				if err != nil {
					b.Fatal(err)
				}
				members := make([]messaging.Agent, fanout)
				var queue messaging.QueueID
				for i := range members {
					members[i], err = broker.Register(b.Context(), fmt.Sprint(i))
					if err != nil {
						b.Fatal(err)
					}
					queue, err = members[i].Subscribe(b.Context(), "team", messaging.ChannelOptions{})
					if err != nil {
						b.Fatal(err)
					}
				}
				out := messaging.Outgoing{Body: strings.Repeat("x", size)}
				handler := func(context.Context, []messaging.Message) error { return nil }
				cycle := func() {
					if receipt, err := sender.Publish(b.Context(), queue, out); err != nil || receipt.Recipients != fanout {
						b.Fatalf("publish %+v %v", receipt, err)
					}
					for _, member := range members {
						if n, err := member.Consume(b.Context(), options(), handler); err != nil || n != 1 {
							b.Fatalf("consume %d %v", n, err)
						}
					}
				}
				cycle()
				b.ReportAllocs()
				b.ResetTimer()
				for b.Loop() {
					cycle()
				}
			})
		}
	}
}

// BenchmarkEmptyMemberships includes construction, joined subscriptions and Close.
// Like BenchmarkEmptyInboxes, this measures allocation traffic rather than RSS.
func BenchmarkEmptyMemberships(b *testing.B) {
	for _, count := range []int{1, 32} {
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			cfg := config()
			cfg.Limits.MaxAgents = count
			ids := make([]string, count)
			for i := range ids {
				ids[i] = fmt.Sprint(i)
			}
			b.ReportAllocs()
			for b.Loop() {
				broker, err := embedded.New(b.Context(), cfg)
				if err != nil {
					b.Fatal(err)
				}
				for _, id := range ids {
					member, err := broker.Register(b.Context(), id)
					if err != nil {
						b.Fatal(err)
					}
					if _, err = member.Subscribe(b.Context(), "team", messaging.ChannelOptions{}); err != nil {
						b.Fatal(err)
					}
				}
				if err := broker.Close(b.Context()); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
