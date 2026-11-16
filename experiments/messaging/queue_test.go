//go:build !embeddedonly

package messaging

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

var testLimits = Limits{Messages: 128, Bytes: 1 << 20, InboxMessages: 64, InboxBytes: 1 << 19, MessageBytes: 1 << 16}

func factories() map[string]func(*testing.T, Limits) Queue {
	fs := map[string]func(*testing.T, Limits) Queue{
		"embedded": func(t *testing.T, l Limits) Queue {
			q, err := NewMemory([]string{"a", "b"}, l)
			if err != nil {
				t.Fatal(err)
			}
			return q
		},
	}
	if addr := os.Getenv("ZENLOOP_TEST_VALKEY"); addr != "" {
		for _, tuned := range []bool{false, true} {
			fs[fmt.Sprintf("valkey-tuned-%t", tuned)] = func(t *testing.T, l Limits) Queue {
				q, err := NewValkey(t.Context(), ValkeyConfig{Address: addr, Namespace: fmt.Sprintf("test-%d", time.Now().UnixNano()), Inboxes: []string{"a", "b"}, Limits: l, Tuned: tuned})
				if err != nil {
					t.Fatal(err)
				}
				return q
			}
		}
	}
	return fs
}

func setup(t *testing.T, f func(*testing.T, Limits) Queue, l Limits) (Queue, context.Context) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	q := f(t, l)
	t.Cleanup(func() { cancel(); q.Close() })
	return q, ctx
}

func publish(t *testing.T, ctx context.Context, q Queue, inbox string, ids ...string) {
	t.Helper()
	for _, id := range ids {
		if err := q.Publish(ctx, inbox, Message{ID: id, From: "lead", Body: id, SentAt: 42}); err != nil {
			t.Fatal(err)
		}
	}
}

func peek(t *testing.T, ctx context.Context, q Queue, want ...string) {
	t.Helper()
	ms, err := q.Peek(ctx, "a", 64)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(ms))
	for _, m := range ms {
		got = append(got, m.ID)
		if m.From != "lead" || m.Body != m.ID || m.SentAt != 42 {
			t.Fatalf("corrupt message: %+v", m)
		}
	}
	if !reflect.DeepEqual(got, append([]string{}, want...)) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestQueueContract(t *testing.T) {
	for name, f := range factories() {
		t.Run(name, func(t *testing.T) {
			t.Run("inspection-and-consumption", func(t *testing.T) {
				q, ctx := setup(t, f, testLimits)
				publish(t, ctx, q, "a", "A", "B", "C")
				peek(t, ctx, q, "A", "B", "C")
				peek(t, ctx, q, "A", "B", "C")
				ms, err := q.Peek(ctx, "a", 1)
				if err != nil {
					t.Fatal(err)
				}
				ms[0].Body = "changed"
				ms[0].ID = "changed"
				peek(t, ctx, q, "A", "B", "C")
				other, err := q.Peek(ctx, "b", 8)
				if err != nil || len(other) != 0 {
					t.Fatalf("other inbox: %v %v", other, err)
				}
				err = q.Consume(ctx, "a", 2, func(_ context.Context, batch []Message) error {
					if len(batch) != 2 || batch[0].ID != "A" || batch[1].ID != "B" {
						return fmt.Errorf("batch %v", batch)
					}
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
				peek(t, ctx, q, "C")
			})
			t.Run("failed-mutating-handler", func(t *testing.T) {
				q, ctx := setup(t, f, testLimits)
				publish(t, ctx, q, "a", "A", "B", "C")
				sentinel := errors.New("save failed")
				err := q.Consume(ctx, "a", 2, func(_ context.Context, b []Message) error { b[0] = Message{Body: "changed"}; return sentinel })
				if !errors.Is(err, sentinel) {
					t.Fatal(err)
				}
				peek(t, ctx, q, "A", "B", "C")
				if err = q.Consume(ctx, "a", 2, func(_ context.Context, b []Message) error {
					if b[0].ID != "A" || b[1].ID != "B" {
						return errors.New("lost pending batch")
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				peek(t, ctx, q, "C")
			})
			t.Run("success-races-cancellation", func(t *testing.T) {
				q, ctx := setup(t, f, testLimits)
				publish(t, ctx, q, "a", "A")
				callCtx, cancel := context.WithCancel(ctx)
				defer cancel()
				err := q.Consume(callCtx, "a", 1, func(context.Context, []Message) error { cancel(); return nil })
				if err != nil {
					t.Fatal(err)
				}
				peek(t, ctx, q)
			})
			t.Run("reservation-and-busy", func(t *testing.T) {
				l := testLimits
				l.Messages = 1
				l.InboxMessages = 1
				q, ctx := setup(t, f, l)
				publish(t, ctx, q, "a", "A")
				entered, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
				callCtx, cancel := context.WithCancel(ctx)
				defer cancel()
				go func() {
					done <- q.Consume(callCtx, "a", 1, func(c context.Context, b []Message) error {
						close(entered)
						select {
						case <-release:
							return errors.New("save failed")
						case <-c.Done():
							return c.Err()
						}
					})
				}()
				t.Cleanup(func() {
					cancel()
					select {
					case <-done:
					case <-time.After(time.Second):
					}
				})
				select {
				case <-entered:
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
				peek(t, ctx, q, "A")
				if err := q.Publish(ctx, "b", Message{Body: "B"}); !errors.Is(err, ErrFull) {
					t.Fatalf("reservation capacity: %v", err)
				}
				if err := q.Consume(ctx, "a", 1, func(context.Context, []Message) error { return nil }); !errors.Is(err, ErrBusy) {
					t.Fatalf("second consumer: %v", err)
				}
				close(release)
				select {
				case err := <-done:
					if err == nil {
						t.Fatal("expected save failure")
					}
					done <- err
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
				peek(t, ctx, q, "A")
			})
			t.Run("capacity", func(t *testing.T) {
				l := Limits{Messages: 3, Bytes: 4096, InboxMessages: 2, InboxBytes: 4096, MessageBytes: 8}
				q, ctx := setup(t, f, l)
				for _, target := range []string{"a", "a", "b"} {
					if err := q.Publish(ctx, target, Message{Body: "1234"}); err != nil {
						t.Fatal(err)
					}
				}
				for _, target := range []string{"a", "b"} {
					if err := q.Publish(ctx, target, Message{Body: "x"}); !errors.Is(err, ErrFull) {
						t.Fatalf("capacity: %v", err)
					}
				}
				if err := q.Publish(ctx, "b", Message{Body: "123456789"}); !errors.Is(err, ErrFull) {
					t.Fatal(err)
				}
				if err := q.Consume(ctx, "a", 2, func(context.Context, []Message) error { return nil }); err != nil {
					t.Fatal(err)
				}
				if err := q.Publish(ctx, "b", Message{Body: "1234"}); err != nil {
					t.Fatal(err)
				}
			})
			t.Run("wake-cancel-close", func(t *testing.T) {
				q, ctx := setup(t, f, testLimits)
				callCtx, cancel := context.WithCancel(ctx)
				var workers sync.WaitGroup
				t.Cleanup(func() {
					cancel()
					q.Close()
					joined := make(chan struct{})
					go func() { workers.Wait(); close(joined) }()
					select {
					case <-joined:
					case <-time.After(time.Second):
						t.Error("consumer cleanup did not finish")
					}
				})
				done := make(chan error, 1)
				workers.Go(func() {
					done <- q.Consume(callCtx, "a", 1, func(context.Context, []Message) error { return errors.New("unexpected handler") })
				})
				waitBlocked(t, ctx, q)
				cancel()
				select {
				case err := <-done:
					if !errors.Is(err, context.Canceled) {
						t.Fatalf("expected cancellation, got %v", err)
					}
				case <-ctx.Done():
					t.Fatal("cancel did not unblock")
				}
				workers.Go(func() {
					done <- q.Consume(ctx, "a", 1, func(_ context.Context, b []Message) error {
						if b[0].ID != "A" {
							return errors.New("wrong message")
						}
						return nil
					})
				})
				waitBlocked(t, ctx, q)
				publish(t, ctx, q, "a", "A")
				select {
				case err := <-done:
					if err != nil {
						t.Fatal(err)
					}
				case <-ctx.Done():
					t.Fatal("publish did not wake")
				}
				workers.Go(func() { done <- q.Consume(ctx, "a", 1, func(context.Context, []Message) error { return nil }) })
				waitBlocked(t, ctx, q)
				q.Close()
				q.Close()
				select {
				case err := <-done:
					if err == nil {
						t.Fatal("closed read succeeded")
					}
				case <-ctx.Done():
					t.Fatal("close did not unblock")
				}
				if err := q.Publish(ctx, "a", Message{}); !errors.Is(err, ErrClosed) {
					t.Fatal(err)
				}
				if _, err := q.Peek(ctx, "a", 1); !errors.Is(err, ErrClosed) {
					t.Fatal(err)
				}
			})
			t.Run("byte-limits", func(t *testing.T) {
				for _, which := range []string{"global", "inbox", "message"} {
					t.Run(which, func(t *testing.T) {
						l := testLimits
						switch which {
						case "global":
							l.Bytes = 6
						case "inbox":
							l.InboxBytes = 6
						case "message":
							l.MessageBytes = 4
						}
						q, ctx := setup(t, f, l)
						if which == "message" {
							if err := q.Publish(ctx, "a", Message{Body: "12345"}); !errors.Is(err, ErrFull) {
								t.Fatalf("oversized on empty: %v", err)
							}
						}
						if err := q.Publish(ctx, "a", Message{Body: "1234"}); err != nil {
							t.Fatal(err)
						}
						if which == "message" {
							return
						}
						target := "a"
						if which == "global" {
							target = "b"
						}
						if err := q.Publish(ctx, target, Message{Body: "123"}); !errors.Is(err, ErrFull) {
							t.Fatalf("byte limit: %v", err)
						}
						if err := q.Consume(ctx, "a", 1, func(context.Context, []Message) error { return nil }); err != nil {
							t.Fatal(err)
						}
						if err := q.Publish(ctx, target, Message{Body: "123"}); err != nil {
							t.Fatalf("capacity not restored: %v", err)
						}
					})
				}
			})
			t.Run("invalid-and-precanceled", func(t *testing.T) {
				q, ctx := setup(t, f, testLimits)
				if err := q.Publish(ctx, "missing", Message{}); !errors.Is(err, ErrInbox) {
					t.Fatal(err)
				}
				if _, err := q.Peek(ctx, "missing", 1); !errors.Is(err, ErrInbox) {
					t.Fatal(err)
				}
				if err := q.Consume(ctx, "missing", 1, func(context.Context, []Message) error { return nil }); !errors.Is(err, ErrInbox) {
					t.Fatal(err)
				}
				if _, err := q.Peek(ctx, "a", 0); err == nil {
					t.Fatal("zero peek accepted")
				}
				if err := q.Consume(ctx, "a", 0, func(context.Context, []Message) error { return nil }); err == nil {
					t.Fatal("zero consume accepted")
				}
				if err := q.Consume(ctx, "a", 1, nil); err == nil {
					t.Fatal("nil handler accepted")
				}
				publish(t, ctx, q, "a", "A")
				c, cancel := context.WithCancel(ctx)
				cancel()
				if err := q.Consume(c, "a", 1, func(context.Context, []Message) error { t.Error("canceled handler invoked"); return nil }); !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
				peek(t, ctx, q, "A")
			})
			t.Run("concurrent-producers", func(t *testing.T) {
				q, ctx := setup(t, f, testLimits)
				var wg sync.WaitGroup
				errs := make(chan error, 4)
				for p := range 4 {
					wg.Go(func() {
						for i := range 12 {
							m := Message{ID: fmt.Sprintf("%d:%d", p, i), Body: "data"}
							if err := q.Publish(ctx, "a", m); err != nil {
								errs <- err
								return
							}
						}
					})
				}
				wg.Wait()
				close(errs)
				for err := range errs {
					t.Fatal(err)
				}
				ms, err := q.Peek(ctx, "a", 64)
				if err != nil {
					t.Fatal(err)
				}
				if len(ms) != 48 {
					t.Fatalf("count %d", len(ms))
				}
				next := make([]int, 4)
				for _, m := range ms {
					var p, i int
					if _, err := fmt.Sscanf(m.ID, "%d:%d", &p, &i); err != nil || p < 0 || p >= 4 || i != next[p] {
						t.Fatalf("order %s next %v", m.ID, next)
					}
					next[p]++
				}
			})
		})
	}
}

// Valkey readiness sampling is test-only and outside benchmark CPU windows.
func waitBlocked(t *testing.T, ctx context.Context, q Queue) {
	t.Helper()
	if v, ok := q.(*valkeyQueue); ok {
		for ctx.Err() == nil {
			s, err := v.client.Do(ctx, v.client.B().Info().Section("clients").Build()).ToString()
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(s, "blocked_clients:1\r\n") {
				return
			}
			runtime.Gosched()
		}
		t.Fatal("BLOCK did not reach server")
	} else {
		m := q.(*memoryQueue)
		for ctx.Err() == nil {
			if m.boxes["a"].consumer.Load() {
				return
			}
			runtime.Gosched()
		}
		t.Fatal("consumer did not start")
	}
}

func TestValkeyReconnect(t *testing.T) {
	addr := os.Getenv("ZENLOOP_TEST_VALKEY")
	if addr == "" {
		t.Skip("set ZENLOOP_TEST_VALKEY for real-server checks")
	}
	cfg := ValkeyConfig{Address: addr, Namespace: fmt.Sprintf("reconnect-%d", time.Now().UnixNano()), Inboxes: []string{"a"}, Limits: testLimits, Tuned: true}
	q, err := NewValkey(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(q.Close)
	publish(t, t.Context(), q, "a", "A")
	if err = q.Consume(t.Context(), "a", 1, func(context.Context, []Message) error { return errors.New("failed") }); err == nil {
		t.Fatal("expected error")
	}
	q.Close()
	q, err = NewValkey(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close()
	peek(t, t.Context(), q, "A")
	if err = q.Consume(t.Context(), "a", 1, func(context.Context, []Message) error { return nil }); err != nil {
		t.Fatal(err)
	}
	peek(t, t.Context(), q)
}

func TestConstructorValidation(t *testing.T) {
	for _, names := range [][]string{{""}, {"a", "a"}} {
		if q, err := NewMemory(names, testLimits); err == nil {
			q.Close()
			t.Fatalf("invalid names accepted: %v", names)
		}
		if q, err := NewValkey(t.Context(), ValkeyConfig{Address: "127.0.0.1:1", Namespace: "invalid", Inboxes: names, Limits: testLimits}); err == nil {
			q.Close()
			t.Fatal("invalid names accepted")
		}
	}
	if q, err := NewMemory([]string{"a"}, Limits{}); err == nil {
		q.Close()
		t.Fatal("invalid limits accepted")
	}
	if q, err := NewValkey(t.Context(), ValkeyConfig{Address: "127.0.0.1:1", Namespace: "invalid", Inboxes: []string{"a"}}); err == nil {
		q.Close()
		t.Fatal("invalid limits accepted")
	}
}

func TestValkeySharedAndIsolatedNamespaces(t *testing.T) {
	addr := os.Getenv("ZENLOOP_TEST_VALKEY")
	if addr == "" {
		t.Skip("requires real Valkey")
	}
	cfg := ValkeyConfig{Address: addr, Namespace: fmt.Sprintf("shared-%d", time.Now().UnixNano()), Inboxes: []string{"a"}, Limits: testLimits, Tuned: true}
	q, err := NewValkey(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(q.Close)
	peer, err := NewValkey(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(peer.Close)
	cfg.Namespace += "-other"
	isolated, err := NewValkey(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(isolated.Close)
	publish(t, t.Context(), q, "a", "A")
	peek(t, t.Context(), peer, "A")
	peek(t, t.Context(), isolated)
	if err = peer.Consume(t.Context(), "a", 1, func(context.Context, []Message) error { return nil }); err != nil {
		t.Fatal(err)
	}
	peek(t, t.Context(), q)
}

// BenchmarkQueue isolates a warmed, depth-one publish/save cycle. It excludes
// payload/ID generation and constructor cost, not client background allocations.
func BenchmarkQueue(b *testing.B) {
	for _, mode := range []string{"embedded", "valkey-default", "valkey-tuned"} {
		for _, size := range []int{1024, 16384} {
			b.Run(fmt.Sprintf("%s/%d", mode, size), func(b *testing.B) {
				var q Queue
				var err error
				if mode == "embedded" {
					q, err = NewMemory([]string{"a"}, testLimits)
				} else {
					addr := os.Getenv("ZENLOOP_TEST_VALKEY")
					if addr == "" {
						b.Skip("requires real Valkey")
					}
					q, err = NewValkey(b.Context(), ValkeyConfig{Address: addr, Namespace: fmt.Sprintf("alloc-%d", time.Now().UnixNano()), Inboxes: []string{"a"}, Limits: testLimits, Tuned: mode == "valkey-tuned"})
				}
				if err != nil {
					b.Fatal(err)
				}
				b.Cleanup(q.Close)
				m := Message{ID: "allocation", From: "lead", Body: strings.Repeat("x", size)}
				handler := func(context.Context, []Message) error { return nil }
				if err = q.Publish(b.Context(), "a", m); err != nil {
					b.Fatal(err)
				}
				if err = q.Consume(b.Context(), "a", 1, handler); err != nil {
					b.Fatal(err)
				}
				b.ReportAllocs()
				b.ResetTimer()
				for b.Loop() {
					if err = q.Publish(b.Context(), "a", m); err != nil {
						b.Fatal(err)
					}
					if err = q.Consume(b.Context(), "a", 1, handler); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}
