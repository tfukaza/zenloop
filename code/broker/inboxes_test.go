package broker_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/tfukaza/zenloop/code/broker"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/messaging/embedded"
	"github.com/tfukaza/zenloop/sdk/messaging/messagingtest"
)

func contractBroker(t *testing.T, backend string, cfg messaging.Config) messaging.Broker {
	t.Helper()
	if backend == "remote" {
		return startBroker(t, func(c *broker.Config) { c.Messaging = cfg }).client(t)
	}
	b, err := embedded.New(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close(context.Background()) })
	return b
}

func TestRemoteMessagingContract(t *testing.T) {
	messagingtest.Run(t, func(t *testing.T, cfg messaging.Config) messaging.Broker {
		return contractBroker(t, "remote", cfg)
	})
}

func TestServicePolicyAndRevalidation(t *testing.T) {
	entered := make(chan struct{})
	release, open := unblock(t)
	var once sync.Once
	g := startBroker(t, func(c *broker.Config) {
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
