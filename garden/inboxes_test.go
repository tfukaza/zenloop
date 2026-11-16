package garden_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/tfukaza/zenloop/garden"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/messaging/embedded"
)

func contractBroker(t *testing.T, backend string, cfg messaging.Config) messaging.Broker {
	t.Helper()
	if backend == "remote" {
		return startGarden(t, func(c *garden.Config) { c.Messaging = cfg }).client(t)
	}
	b, err := embedded.New(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close(context.Background()) })
	return b
}

func TestDirectInboxContract(t *testing.T) {
	for _, backend := range []string{"embedded", "remote"} {
		t.Run(backend, func(t *testing.T) {
			b := contractBroker(t, backend, queueConfig())
			sender := registered(t, b, "sender")
			receiver := registered(t, b, "receiver")
			if _, err := b.Register(t.Context(), "sender"); !errors.Is(err, messaging.ErrDuplicateAgent) {
				t.Fatalf("duplicate: %v", err)
			}
			type item struct {
				body    string
				urgency messaging.Urgency
			}
			wireBytes := string([]byte{0xff, 0, 0xc0, 'x'})
			for _, m := range []item{{"N1", messaging.Normal}, {"U1", messaging.Urgent}, {"N2", messaging.Normal}, {"U2", messaging.Urgent}, {wireBytes, messaging.Normal}} {
				published(t, sender, receiver.Inbox(), m.body, m.urgency)
			}
			ms := pending(t, receiver)
			want := []string{"U1", "U2", "N1", "N2", wireBytes}
			got := make([]string, len(ms))
			for i, m := range ms {
				got[i] = m.Body
				if m.From != "sender" || m.Queue != receiver.Inbox() || m.ID == "" {
					t.Fatalf("identity: %+v", m)
				}
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("bodies %q, want %q", got, want)
			}
			original := append([]messaging.Message(nil), ms...)
			ms[0].Body = "changed"
			ms[0].From = "forged"
			ms[0].ID = "forged"
			if again := pending(t, receiver); !reflect.DeepEqual(again, original) {
				t.Fatalf("inspection mutated queue: %+v", again)
			}
			failure := errors.New("save failed")
			opts := readOptions()
			opts.MaxMessages = 2
			n, err := receiver.Consume(t.Context(), opts, func(_ context.Context, batch []messaging.Message) error {
				if !reflect.DeepEqual(batch, original[:2]) {
					return fmt.Errorf("wrong batch: %+v", batch)
				}
				batch[0].Body = "mutated"
				return failure
			})
			if n != 0 || !errors.Is(err, failure) {
				t.Fatalf("failed save: %d %v", n, err)
			}
			if again := pending(t, receiver); !reflect.DeepEqual(again, original) {
				t.Fatal("failed mutable save lost messages")
			}
			n, err = receiver.Consume(t.Context(), opts, func(context.Context, []messaging.Message) error { return nil })
			if n != 2 || err != nil {
				t.Fatalf("successful save: %d %v", n, err)
			}
			if again := pending(t, receiver); !reflect.DeepEqual(again, original[2:]) {
				t.Fatalf("remaining: %+v", again)
			}
			tooSmall := readOptions()
			tooSmall.MaxBytes = 1
			if _, err := receiver.Peek(t.Context(), tooSmall); !errors.Is(err, messaging.ErrBatchTooSmall) {
				t.Fatalf("small read: %v", err)
			}
			if err := b.Unregister(t.Context(), receiver.ID()); err != nil {
				t.Fatal(err)
			}
			fresh := registered(t, b, "receiver")
			if fresh.Inbox() == receiver.Inbox() {
				t.Fatal("reused inbox")
			}
			if _, err := receiver.Publish(t.Context(), sender.Inbox(), messaging.Outgoing{Body: "stale"}); !errors.Is(err, messaging.ErrUnregistered) {
				t.Fatalf("stale handle: %v", err)
			}
			if _, err := sender.Publish(t.Context(), receiver.Inbox(), messaging.Outgoing{}); !errors.Is(err, messaging.ErrUnknownQueue) {
				t.Fatalf("stale destination: %v", err)
			}
		})
	}
}

func TestDirectInboxQuotaContract(t *testing.T) {
	for _, backend := range []string{"embedded", "remote"} {
		for _, bound := range []string{"count", "bytes", "empty"} {
			t.Run(backend+"/"+bound, func(t *testing.T) {
				cfg := queueConfig()
				body := "1234"
				switch bound {
				case "count":
					cfg.Limits.MaxPendingMessages = 1
				case "bytes":
					cfg.Limits.MaxPendingBytes = 5
				case "empty":
					cfg.Limits.MaxInboxMessages = 1
					body = ""
				}
				b := contractBroker(t, backend, cfg)
				a := registered(t, b, "a")
				other := registered(t, b, "other")
				first := published(t, a, a.Inbox(), body, messaging.Unspecified)
				target := other.Inbox()
				if bound == "empty" {
					target = a.Inbox()
				}
				if _, err := a.Publish(t.Context(), target, messaging.Outgoing{Body: body}); !errors.Is(err, messaging.ErrFull) {
					t.Fatalf("overflow: %v", err)
				}
				ms := pending(t, a)
				if len(ms) != 1 || ms[0].ID != first.MessageID {
					t.Fatalf("partial publication: %+v", ms)
				}
				if otherMessages := pending(t, other); len(otherMessages) != 0 {
					t.Fatalf("partial destination: %+v", otherMessages)
				}
				if _, err := a.Consume(t.Context(), readOptions(), func(context.Context, []messaging.Message) error { return nil }); err != nil {
					t.Fatal(err)
				}
				published(t, a, target, body, messaging.Unspecified)
			})
		}
	}
}

func TestDirectInboxReservationContract(t *testing.T) {
	for _, backend := range []string{"embedded", "remote"} {
		t.Run(backend, func(t *testing.T) {
			b := contractBroker(t, backend, queueConfig())
			a := registered(t, b, "a")
			published(t, a, a.Inbox(), "original", messaging.Normal)
			entered := make(chan struct{})
			release, open := unblock(t)
			finished := make(chan error, 1)
			go func() {
				n, err := a.Consume(t.Context(), readOptions(), func(_ context.Context, ms []messaging.Message) error {
					close(entered)
					<-release
					ms[0] = messaging.Message{Body: "replacement"}
					return nil
				})
				if err == nil && n != 1 {
					err = fmt.Errorf("saved %d", n)
				}
				finished <- err
			}()
			await(t, entered)
			if _, err := a.Consume(t.Context(), readOptions(), func(context.Context, []messaging.Message) error { return nil }); !errors.Is(err, messaging.ErrBusy) {
				t.Fatalf("second consumer: %v", err)
			}
			if err := b.Unregister(t.Context(), a.ID()); !errors.Is(err, messaging.ErrBusy) {
				t.Fatalf("unregister during save: %v", err)
			}
			published(t, a, a.Inbox(), "new urgent", messaging.Urgent)
			if ms := pending(t, a); len(ms) != 2 || ms[0].Body != "new urgent" {
				t.Fatalf("peek while reserved: %+v", ms)
			}
			open()
			if err := doneError(t, finished); err != nil {
				t.Fatal(err)
			}
			if ms := pending(t, a); len(ms) != 1 || ms[0].Body != "new urgent" {
				t.Fatalf("wrong reserved removal: %+v", ms)
			}
			func() {
				defer func() {
					if recover() != "handler panic" {
						t.Error("panic not propagated")
					}
				}()
				_, _ = a.Consume(t.Context(), readOptions(), func(context.Context, []messaging.Message) error { panic("handler panic") })
			}()
			if ms := pending(t, a); len(ms) != 1 {
				t.Fatal("panic consumed message")
			}
			if n, err := a.Consume(t.Context(), readOptions(), func(context.Context, []messaging.Message) error { return nil }); err != nil || n != 1 {
				t.Fatalf("reservation after panic: %d %v", n, err)
			}
		})
	}
}

func TestWaitHasIndependentNotificationConsumer(t *testing.T) {
	for _, backend := range []string{"embedded", "remote"} {
		t.Run(backend, func(t *testing.T) {
			b := contractBroker(t, backend, queueConfig())
			a := registered(t, b, "a")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			drained := make(chan struct{})
			go func() {
				defer close(drained)
				for {
					select {
					case _, ok := <-a.Notifications():
						if !ok {
							return
						}
					case <-ctx.Done():
						return
					}
				}
			}()
			t.Cleanup(func() { cancel(); await(t, drained) })
			for i := range 8 {
				opts := readOptions()
				opts.Wait = true
				done := make(chan error, 1)
				go func() {
					_, err := a.Consume(ctx, opts, func(_ context.Context, ms []messaging.Message) error {
						if len(ms) != 1 || ms[0].Body != fmt.Sprint(i) {
							return fmt.Errorf("wrong wait batch: %+v", ms)
						}
						return nil
					})
					done <- err
				}()
				published(t, a, a.Inbox(), fmt.Sprint(i), messaging.Unspecified)
				if err := doneError(t, done); err != nil {
					t.Fatal(err)
				}
			}
			callCtx, stop := context.WithCancel(ctx)
			opts := readOptions()
			opts.Wait = true
			done := make(chan error, 1)
			go func() {
				_, err := a.Consume(callCtx, opts, func(context.Context, []messaging.Message) error { return errors.New("unexpected handler") })
				done <- err
			}()
			stop()
			if err := doneError(t, done); !errors.Is(err, context.Canceled) {
				t.Fatalf("wait cancellation: %v", err)
			}
			if n, err := a.Consume(ctx, readOptions(), func(context.Context, []messaging.Message) error { return nil }); err != nil || n != 0 {
				t.Fatalf("after canceled wait: %d %v", n, err)
			}
		})
	}
}

func TestServicePolicyAndRevalidation(t *testing.T) {
	entered := make(chan struct{})
	release, open := unblock(t)
	var once sync.Once
	g := startGarden(t, func(c *garden.Config) {
		c.Messaging.Limits.MaxMessageBytes = 16
		c.Messaging.Callbacks.Authorize = func(op messaging.OperationContext) error {
			if op.AgentID == "denied" {
				return fmt.Errorf("host rejected: %w", messaging.ErrDenied)
			}
			return messaging.DefaultAuthorize(op)
		}
		c.Messaging.Callbacks.PreparePublish = func(pc messaging.PublishContext) (messaging.Outgoing, error) {
			if pc.Outgoing.Body == "held" {
				once.Do(func() { close(entered) })
				select {
				case <-release:
				case <-pc.Done():
					return messaging.Outgoing{}, pc.Err()
				}
			}
			if pc.Outgoing.Body == "large" {
				return messaging.Outgoing{Body: strings.Repeat("x", 17)}, nil
			}
			pc.AgentID = "forged"
			pc.Queue = "forged"
			return messaging.Outgoing{Body: "changed", Urgency: messaging.Normal}, nil
		}
	})
	leadClient := g.client(t)
	receiverClient := g.client(t)
	lead := registered(t, leadClient, "lead")
	receiver := registered(t, receiverClient, "receiver")
	denied := registered(t, leadClient, "denied")
	if _, err := denied.Publish(t.Context(), receiver.Inbox(), messaging.Outgoing{}); !errors.Is(err, messaging.ErrDenied) {
		t.Fatalf("policy: %v", err)
	}
	if _, err := lead.Publish(t.Context(), receiver.Inbox(), messaging.Outgoing{Body: "large"}); !errors.Is(err, messaging.ErrTooLarge) {
		t.Fatalf("transformed limit: %v", err)
	}
	if ms := pending(t, receiver); len(ms) != 0 {
		t.Fatal("rejected publication changed queue")
	}
	published(t, lead, receiver.Inbox(), "raw", messaging.Urgent)
	if ms := pending(t, receiver); len(ms) != 1 || ms[0].From != "lead" || ms[0].Body != "changed" || ms[0].Urgency != messaging.Normal {
		t.Fatalf("hook forged identity: %+v", ms)
	}
	done := make(chan error, 1)
	go func() {
		_, err := lead.Publish(t.Context(), receiver.Inbox(), messaging.Outgoing{Body: "held"})
		done <- err
	}()
	await(t, entered)
	if err := receiverClient.Unregister(t.Context(), receiver.ID()); err != nil {
		t.Fatal(err)
	}
	fresh := registered(t, receiverClient, "receiver")
	open()
	if err := doneError(t, done); !errors.Is(err, messaging.ErrUnknownQueue) {
		t.Fatalf("replaced recipient: %v", err)
	}
	if ms := pending(t, fresh); len(ms) != 0 {
		t.Fatal("old publication reached replacement")
	}
}

func TestAgentIdentityPreservesBytes(t *testing.T) {
	for _, backend := range []string{"embedded", "remote"} {
		t.Run(backend, func(t *testing.T) {
			b := contractBroker(t, backend, queueConfig())
			id := string([]byte{'a', 0xff, 0, 'z'})
			a := registered(t, b, id)
			r := published(t, a, a.Inbox(), "identity", messaging.Normal)
			if ms := pending(t, a); len(ms) != 1 || ms[0].From != id || ms[0].ID != r.MessageID {
				t.Fatalf("identity bytes changed: %+v", ms)
			}
			if err := b.Unregister(t.Context(), id); err != nil {
				t.Fatal(err)
			}
			fresh := registered(t, b, id)
			if fresh.Inbox() == a.Inbox() {
				t.Fatal("inbox reused")
			}
		})
	}
}

func TestReadByteBudgetContract(t *testing.T) {
	for _, backend := range []string{"embedded", "remote"} {
		t.Run(backend, func(t *testing.T) {
			b := contractBroker(t, backend, queueConfig())
			a := registered(t, b, "a")
			for _, body := range []string{"", "a", "bc", "def"} {
				published(t, a, a.Inbox(), body, messaging.Normal)
			}
			opts := messaging.ReadOptions{MaxMessages: 3, MaxBytes: 3}
			ms, err := a.Peek(t.Context(), opts)
			if err != nil || len(ms) != 3 || ms[0].Body != "" || ms[1].Body != "a" || ms[2].Body != "bc" {
				t.Fatalf("actual-byte/count budget lost tiny messages: %+v %v", ms, err)
			}
			if n, err := a.Consume(t.Context(), opts, func(context.Context, []messaging.Message) error { return nil }); err != nil || n != 3 {
				t.Fatalf("small batch save: %d %v", n, err)
			}
			opts.MaxBytes = 2
			if _, err := a.Peek(t.Context(), opts); !errors.Is(err, messaging.ErrBatchTooSmall) {
				t.Fatalf("three-byte head fit two-byte budget: %v", err)
			}
			opts.MaxBytes = 3
			if n, err := a.Consume(t.Context(), opts, func(_ context.Context, ms []messaging.Message) error {
				if len(ms) != 1 || ms[0].Body != "def" {
					return fmt.Errorf("wrong remaining body: %+v", ms)
				}
				return nil
			}); err != nil || n != 1 {
				t.Fatalf("exact three-byte head: %d %v", n, err)
			}
			for _, body := range []string{"a", "bbb", "c"} {
				published(t, a, a.Inbox(), body, messaging.Urgent)
			}
			published(t, a, a.Inbox(), "", messaging.Normal)
			opts.MaxMessages = 64
			ms, err = a.Peek(t.Context(), opts)
			if err != nil || len(ms) != 1 || ms[0].Body != "a" {
				t.Fatalf("read skipped oversized FIFO boundary: %+v %v", ms, err)
			}
			if _, err := a.Consume(t.Context(), opts, func(context.Context, []messaging.Message) error { return nil }); err != nil {
				t.Fatal(err)
			}
			opts.MaxBytes = 2
			if _, err := a.Peek(t.Context(), opts); !errors.Is(err, messaging.ErrBatchTooSmall) {
				t.Fatalf("read skipped oversized urgent head for smaller delivery: %v", err)
			}
		})
	}
}

func TestEmptyReadsPreserveNormalMessages(t *testing.T) {
	for _, backend := range []string{"embedded", "remote"} {
		t.Run(backend, func(t *testing.T) {
			b := contractBroker(t, backend, queueConfig())
			a := registered(t, b, "reader")
			empty := func(opts messaging.ReadOptions) {
				t.Helper()
				if ms, err := a.Peek(t.Context(), opts); err != nil || len(ms) != 0 {
					t.Fatalf("empty peek: %+v %v", ms, err)
				}
				n, err := a.Consume(t.Context(), opts, func(context.Context, []messaging.Message) error { return errors.New("unexpected empty handler") })
				if n != 0 || err != nil {
					t.Fatalf("empty consume: %d %v", n, err)
				}
			}
			empty(readOptions())
			receipt := published(t, a, a.Inbox(), "normal remains", messaging.Normal)
			urgent := readOptions()
			urgent.UrgentOnly = true
			empty(urgent)
			n, err := a.Consume(t.Context(), readOptions(), func(_ context.Context, ms []messaging.Message) error {
				if len(ms) != 1 || ms[0].ID != receipt.MessageID || ms[0].Body != "normal remains" || ms[0].Urgency != messaging.Normal {
					return fmt.Errorf("lost normal message: %+v", ms)
				}
				return nil
			})
			if n != 1 || err != nil {
				t.Fatalf("normal consume: %d %v", n, err)
			}
			empty(readOptions())
		})
	}
}
