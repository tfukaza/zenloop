// Package messagingtest checks implementations of the messaging contracts.
package messagingtest

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/messaging"
)

// Factory creates a fresh broker with the requested limits. It owns test cleanup.
type Factory func(*testing.T, messaging.Config) messaging.Broker

// Run exercises transport-independent messaging behavior.
func Run(t *testing.T, makeBroker Factory) {
	t.Run("lifetime", func(t *testing.T) { lifetime(t, makeBroker) })
	t.Run("quota", func(t *testing.T) { directInboxQuotaContract(t, makeBroker) })
	t.Run("directInboxContract", func(t *testing.T) { directInboxContract(t, makeBroker) })
	t.Run("directInboxReservationContract", func(t *testing.T) { directInboxReservationContract(t, makeBroker) })
	t.Run("waitHasIndependentNotificationConsumer", func(t *testing.T) { waitHasIndependentNotificationConsumer(t, makeBroker) })
}

func lifetime(t *testing.T, makeBroker Factory) {
	b := makeBroker(t, queueConfig())
	ids, err := b.ReserveIDs(t.Context(), 2)
	if err != nil || len(ids) != 2 || ids[0] == "" || ids[1] == "" || ids[0] == ids[1] {
		t.Fatalf("reserved identities: %v, %v", ids, err)
	}
	first := registered(t, b, "first")
	notifications := first.Notifications()
	if err := b.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	timeout := time.NewTimer(5 * time.Second)
	defer timeout.Stop()
	open := true
	for open {
		select {
		case _, open = <-notifications:
		case <-timeout.C:
			t.Fatal("broker close left notifications open")
		}
	}

	if _, err := first.Publish(t.Context(), first.Inbox(), messaging.Outgoing{Body: "closed"}); !errors.Is(err, messaging.ErrClosed) {
		t.Fatalf("publish after close: %v", err)
	}
}

func directInboxContract(t *testing.T, makeBroker Factory) {
	b := makeBroker(t, queueConfig())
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
}

func directInboxQuotaContract(t *testing.T, makeBroker Factory) {
	for _, bound := range []string{"count", "bytes", "empty"} {
		t.Run(bound, func(t *testing.T) {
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
			b := makeBroker(t, cfg)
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

func directInboxReservationContract(t *testing.T, makeBroker Factory) {
	b := makeBroker(t, queueConfig())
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
}

func waitHasIndependentNotificationConsumer(t *testing.T, makeBroker Factory) {
	b := makeBroker(t, queueConfig())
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
}

func queueConfig() messaging.Config {
	return messaging.Config{Limits: messaging.Limits{MaxAgents: 16, MaxChannels: 8, MaxPendingMessages: 128, MaxPendingBytes: 1 << 20, MaxInboxMessages: 64, MaxInboxBytes: 1 << 19, MaxMessageBytes: 1 << 16}}
}

func readOptions() messaging.ReadOptions {
	return messaging.ReadOptions{MaxMessages: 64, MaxBytes: 1 << 20}
}

func registered(t *testing.T, b messaging.Broker, id string) messaging.Agent {
	t.Helper()
	a, err := b.Register(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if a.ID() != id || a.Inbox() == "" {
		t.Fatalf("bad registration: %q %q", a.ID(), a.Inbox())
	}
	return a
}
func published(t *testing.T, a messaging.Agent, to messaging.QueueID, body string, urgency messaging.Urgency) messaging.Receipt {
	t.Helper()
	r, err := a.Publish(t.Context(), to, messaging.Outgoing{Body: body, Urgency: urgency})
	if err != nil {
		t.Fatal(err)
	}
	if r.MessageID == "" || r.Queue != to || r.Recipients != 1 {
		t.Fatalf("bad receipt: %+v", r)
	}
	return r
}
func pending(t *testing.T, a messaging.Agent) []messaging.Message {
	t.Helper()
	ms, err := a.Peek(t.Context(), readOptions())
	if err != nil {
		t.Fatal(err)
	}
	return ms
}
func await(t *testing.T, c <-chan struct{}) {
	t.Helper()
	select {
	case <-c:
	case <-time.After(8 * time.Second):
		t.Fatal("operation did not reach synchronization gate")
	}
}
func doneError(t *testing.T, c <-chan error) error {
	t.Helper()
	select {
	case err := <-c:
		return err
	case <-time.After(8 * time.Second):
		t.Fatal("operation did not finish")
		return nil
	}
}
func unblock(t *testing.T) (chan struct{}, func()) {
	t.Helper()
	c := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(c) }) }
	t.Cleanup(release)
	return c, release
}
