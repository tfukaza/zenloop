package messagingtest

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk/messaging"
)

func directInboxContract(t *testing.T, newBackend Factory) {
	b := newBackend(t, queueConfig()).Broker
	sender := registered(t, b, "sender")
	receiver := registered(t, b, "receiver")
	if _, err := b.Register(t.Context(), "sender"); !errors.Is(err, messaging.ErrDuplicateAgent) {
		t.Fatalf("duplicate: %v", err)
	}
	for _, tc := range []struct {
		id   string
		want error
	}{
		{"", messaging.ErrInvalidArgument},
		{strings.Repeat("a", messaging.MaxAgentIDBytes+1), messaging.ErrInvalidArgument},
		{"missing", messaging.ErrUnregistered},
		{string(receiver.Inbox()), messaging.ErrUnregistered},
	} {
		if _, err := sender.Send(t.Context(), tc.id, messaging.Outgoing{}); !errors.Is(err, tc.want) {
			t.Fatalf("send to %q: %v, want %v", tc.id, err, tc.want)
		}
	}
	if _, err := sender.Publish(t.Context(), receiver.Inbox(), messaging.Outgoing{}); !errors.Is(err, messaging.ErrUnknownChannel) {
		t.Fatalf("inbox accepted as publication destination: %v", err)
	}
	type item struct {
		body    string
		urgency messaging.Urgency
	}
	wireBytes := string([]byte{0xff, 0, 0xc0, 'x'})
	for _, m := range []item{{"N1", messaging.Normal}, {"U1", messaging.Urgent}, {"N2", messaging.Normal}, {"U2", messaging.Urgent}, {wireBytes, messaging.Normal}} {
		sent(t, sender, receiver.ID(), m.body, m.urgency)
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
	if _, err := sender.Send(t.Context(), receiver.ID(), messaging.Outgoing{}); !errors.Is(err, messaging.ErrUnregistered) {
		t.Fatalf("send to unregistered ID: %v", err)
	}
	fresh := registered(t, b, "receiver")
	if fresh.Inbox() == receiver.Inbox() {
		t.Fatal("reused inbox")
	}
	if _, err := receiver.Send(t.Context(), sender.ID(), messaging.Outgoing{Body: "stale"}); !errors.Is(err, messaging.ErrUnregistered) {
		t.Fatalf("stale handle: %v", err)
	}
	if _, err := sender.Send(t.Context(), string(receiver.Inbox()), messaging.Outgoing{}); !errors.Is(err, messaging.ErrUnregistered) {
		t.Fatalf("stale destination: %v", err)
	}
	receipt := sent(t, sender, receiver.ID(), "new registration", messaging.Unspecified)
	if ms := pending(t, fresh); len(ms) != 1 || ms[0].ID != receipt.MessageID || ms[0].Queue != fresh.Inbox() || ms[0].Urgency != messaging.Urgent {
		t.Fatalf("fresh registration delivery: %+v", ms)
	}
}

func directInboxQuotaContract(t *testing.T, newBackend Factory) {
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
			b := newBackend(t, cfg).Broker
			a := registered(t, b, "a")
			other := registered(t, b, "other")
			first := sent(t, a, a.ID(), body, messaging.Unspecified)
			target := other.ID()
			if bound == "empty" {
				target = a.ID()
			}
			if _, err := a.Send(t.Context(), target, messaging.Outgoing{Body: body}); !errors.Is(err, messaging.ErrFull) {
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
			sent(t, a, target, body, messaging.Unspecified)
		})
	}
}

func directInboxReservationContract(t *testing.T, newBackend Factory) {
	b := newBackend(t, queueConfig()).Broker
	a := registered(t, b, "a")
	sent(t, a, a.ID(), "original", messaging.Normal)
	entered := make(chan struct{})
	release, open := unblock(t)
	finished := make(chan error, 1)
	go func() {
		n, err := a.Consume(t.Context(), readOptions(), func(_ context.Context, ms []messaging.Message) error {
			close(entered)
			<-release
			if len(ms) != 1 || ms[0].Body != "original" {
				return fmt.Errorf("wrong reservation: %+v", ms)
			}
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
	sent(t, a, a.ID(), "new urgent", messaging.Urgent)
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

func waitHasIndependentNotificationConsumer(t *testing.T, newBackend Factory) {
	b := newBackend(t, queueConfig()).Broker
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
		sent(t, a, a.ID(), fmt.Sprint(i), messaging.Unspecified)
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

func agentIdentityPreservesBytes(t *testing.T, newBackend Factory) {
	b := newBackend(t, queueConfig()).Broker
	id := string([]byte{'a', 0xff, 0, 'z'})
	a := registered(t, b, id)
	r := sent(t, a, a.ID(), "identity", messaging.Normal)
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
}

func readByteBudgetContract(t *testing.T, newBackend Factory) {
	b := newBackend(t, queueConfig()).Broker
	a := registered(t, b, "a")
	for _, body := range []string{"", "a", "bc", "def"} {
		sent(t, a, a.ID(), body, messaging.Normal)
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
		sent(t, a, a.ID(), body, messaging.Urgent)
	}
	sent(t, a, a.ID(), "", messaging.Normal)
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
}

func emptyReadsPreserveNormalMessages(t *testing.T, newBackend Factory) {
	b := newBackend(t, queueConfig()).Broker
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
	receipt := sent(t, a, a.ID(), "normal remains", messaging.Normal)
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
}
