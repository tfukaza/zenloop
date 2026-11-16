package embedded_test

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/messaging/embedded"
)

func TestShutdownJoinsEveryActiveOperation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		owner, cancel := context.WithCancel(t.Context())
		defer cancel()
		entered, canceled := make(chan struct{}, 2), make(chan struct{}, 2)
		releases := [2]chan struct{}{make(chan struct{}), make(chan struct{})}
		var once [2]sync.Once
		open := func(i int) { once[i].Do(func() { close(releases[i]) }) }
		cfg := config()
		cfg.Callbacks.AfterPublish = func(c messaging.PublishResultContext) {
			i := 0
			if c.AgentID == "second" {
				i = 1
			}
			entered <- struct{}{}
			<-c.Done()
			canceled <- struct{}{}
			<-releases[i]
		}
		broker, err := embedded.New(owner, cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			open(0)
			open(1)
			ctx, stop := context.WithTimeout(context.Background(), time.Second)
			defer stop()
			if err := broker.Close(ctx); err != nil {
				t.Error(err)
			}
		}()
		first := register(t, t.Context(), broker, "first")
		second := register(t, t.Context(), broker, "second")
		finished := [2]chan error{make(chan error, 1), make(chan error, 1)}
		for i, a := range []messaging.Agent{first, second} {
			go func() {
				_, err := a.Publish(t.Context(), a.Inbox(), messaging.Outgoing{Body: "committed"})
				finished[i] <- err
			}()
		}
		<-entered
		<-entered
		cancel()
		<-canceled
		<-canceled
		closed := make(chan error, 1)
		go func() { closed <- broker.Close(t.Context()) }()
		synctest.Wait()
		select {
		case err := <-closed:
			t.Fatal("close returned with two admitted observers:", err)
		default:
		}
		if _, err := broker.Register(t.Context(), "late"); !errors.Is(err, messaging.ErrClosed) {
			t.Fatal("registration after shutdown:", err)
		}
		open(0)
		if err := <-finished[0]; err != nil {
			t.Fatal("first committed publication:", err)
		}
		synctest.Wait()
		select {
		case err := <-closed:
			t.Fatal("close returned before the last admitted observer:", err)
		default:
		}
		open(1)
		if err := <-finished[1]; err != nil {
			t.Fatal("second committed publication:", err)
		}
		if err := <-closed; err != nil {
			t.Fatal(err)
		}
	})
}

func TestOperationContextReachesReaders(t *testing.T) {
	type contextKey struct{}
	deadline := time.Now().Add(time.Minute)
	caller, cancel := context.WithDeadline(context.WithValue(t.Context(), contextKey{}, "caller-value"), deadline)
	defer cancel()
	check := func(ctx context.Context) {
		t.Helper()
		if ctx.Value(contextKey{}) != "caller-value" {
			t.Error("caller value was not preserved")
		}
		if got, ok := ctx.Deadline(); !ok || !got.Equal(deadline) {
			t.Errorf("deadline = %v, %v; want %v", got, ok, deadline)
		}
	}
	var events []messaging.EventKind
	var inbox messaging.QueueID
	observe := true
	cfg := config()
	cfg.Callbacks.OnEvent = func(c messaging.EventContext) {
		if !observe || c.Event.Kind != messaging.Inspected && c.Event.Kind != messaging.ConsumeFailed && c.Event.Kind != messaging.Consumed {
			return
		}
		check(c.Context)
		if c.Event.AgentID != "reader" || c.Event.RecipientID != "reader" || c.Event.Queue != inbox || c.Event.Count != 1 {
			t.Errorf("reader event lost metadata: %+v", c.Event)
		}
		if c.Event.Kind == messaging.Consumed && !errors.Is(c.Err(), context.Canceled) {
			t.Error("committed event did not retain caller cancellation:", c.Err())
		}
		events = append(events, c.Event.Kind)
	}
	broker, _ := setup(t, cfg)
	a := register(t, t.Context(), broker, "reader")
	inbox = a.Inbox()
	publish(t, caller, a, a, "saved-body", messaging.Normal)
	inspect(t, caller, a, "saved-body")
	failed := errors.New("save rejected")
	if n, err := a.Consume(caller, options(), func(ctx context.Context, batch []messaging.Message) error {
		check(ctx)
		if len(batch) != 1 || batch[0].Body != "saved-body" {
			t.Errorf("rejected batch: %+v", batch)
		}
		return failed
	}); n != 0 || !errors.Is(err, failed) {
		t.Fatalf("rejected save: count=%d err=%v", n, err)
	}
	if n, err := a.Consume(caller, options(), func(ctx context.Context, batch []messaging.Message) error {
		check(ctx)
		if len(batch) != 1 || batch[0].Body != "saved-body" {
			t.Errorf("retained batch: %+v", batch)
		}
		cancel()
		select {
		case <-ctx.Done():
		default:
			t.Error("handler missed caller cancellation")
		}
		if !errors.Is(ctx.Err(), context.Canceled) {
			t.Error("handler cancellation error:", ctx.Err())
		}
		return nil
	}); n != 1 || err != nil {
		t.Fatalf("saved after cancellation: count=%d err=%v", n, err)
	}
	if want := []messaging.EventKind{messaging.Inspected, messaging.ConsumeFailed, messaging.Consumed}; !reflect.DeepEqual(events, want) {
		t.Fatalf("reader events = %v, want %v", events, want)
	}
	observe = false
	inspect(t, t.Context(), a)
}
