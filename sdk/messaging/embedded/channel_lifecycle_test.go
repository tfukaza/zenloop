package embedded_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"testing"

	"github.com/tfukaza/zenloop/sdk/messaging"
)

func TestChannelDeleteFenceAndConsumePrefix(t *testing.T) {
	closing := make(chan struct{}, 1)
	cfg := config()
	cfg.Callbacks.OnEvent = func(ec messaging.EventContext) {
		if ec.Event.Kind == messaging.QueueClosing {
			closing <- struct{}{}
		}
	}
	b, ctx := setup(t, cfg)
	p := register(t, ctx, b, "publisher")
	saving := register(t, ctx, b, "saving")
	reader := register(t, ctx, b, "reader")
	id := subscribe(t, ctx, saving, "team", messaging.ChannelOptions{Urgency: messaging.Urgent})
	subscribe(t, ctx, reader, "team", messaging.ChannelOptions{})
	publish(t, ctx, p, reader, "before", messaging.Urgent)
	if _, err := p.Publish(ctx, id, messaging.Outgoing{Body: "channel"}); err != nil {
		t.Fatal(err)
	}
	publish(t, ctx, p, reader, "after", messaging.Urgent)
	publish(t, ctx, p, reader, "normal", messaging.Normal)
	saveDone, releaseSave := reserveChannelBatch(t, ctx, saving, options(), nil)
	deletion, _ := asynchronous(t, ctx, func(c context.Context) error {
		return b.DeleteQueue(c, id, messaging.DeleteOptions{Discard: true})
	})
	awaitSignal(t, ctx, closing)
	if q := channelInfo(t, ctx, b, id); !q.Closing {
		t.Fatalf("delete did not mark closing: %+v", q)
	}
	pendingBodies(t, ctx, reader, "before", "channel", "after", "normal")
	if _, err := p.Publish(ctx, id, messaging.Outgoing{Body: "late"}); !errors.Is(err, messaging.ErrQueueClosing) {
		t.Fatal("publish during closing:", err)
	}
	if _, err := p.Subscribe(ctx, "team", messaging.ChannelOptions{}); !errors.Is(err, messaging.ErrQueueClosing) {
		t.Fatal("subscribe during closing:", err)
	}
	if err := b.DeleteQueue(ctx, id, messaging.DeleteOptions{Discard: true}); !errors.Is(err, messaging.ErrQueueClosing) {
		t.Fatal("competing deletion:", err)
	}
	if err := reader.Unsubscribe(ctx, id); !errors.Is(err, messaging.ErrQueueClosing) {
		t.Fatal("unsubscribe during closing:", err)
	}
	var prefix []string
	n, err := reader.Consume(ctx, options(), func(_ context.Context, batch []messaging.Message) error {
		for _, m := range batch {
			prefix = append(prefix, m.Body)
		}
		return nil
	})
	if err != nil || n != 1 || !reflect.DeepEqual(prefix, []string{"before"}) {
		t.Fatalf("read crossed closing boundary: %d %q %v", n, prefix, err)
	}
	if n, err := reader.Consume(ctx, options(), func(context.Context, []messaging.Message) error {
		t.Error("reserved a closing message or skipped its prefix")
		return nil
	}); err != nil || n != 0 {
		t.Fatalf("closing head: %d %v", n, err)
	}
	waitOptions := options()
	waitOptions.Wait = true
	var after []string
	waiting, _ := asynchronous(t, ctx, func(c context.Context) error {
		n, err := reader.Consume(c, waitOptions, func(_ context.Context, batch []messaging.Message) error {
			for _, m := range batch {
				after = append(after, m.Body)
			}
			return nil
		})
		if err == nil && n != 2 {
			return fmt.Errorf("expected two direct messages, got %d", n)
		}
		return err
	})
	releaseSave()
	if err := result(t, ctx, saveDone); err != nil {
		t.Fatal(err)
	}
	if err := result(t, ctx, deletion); err != nil {
		t.Fatal(err)
	}
	if err := result(t, ctx, waiting); err != nil || !reflect.DeepEqual(after, []string{"after", "normal"}) {
		t.Fatalf("wait did not resume after deletion: %q %v", after, err)
	}
	pendingBodies(t, ctx, reader)
	if _, err := p.Publish(ctx, id, messaging.Outgoing{}); !errors.Is(err, messaging.ErrUnknownQueue) {
		t.Fatal("deleted queue still usable:", err)
	}
}

func TestChannelDeleteRollback(t *testing.T) {
	for _, reason := range []string{"cancel", "save-failure", "owner-departure"} {
		t.Run(reason, func(t *testing.T) {
			closing, reopened := make(chan struct{}, 1), make(chan struct{}, 1)
			cfg := config()
			cfg.Callbacks.OnEvent = func(ec messaging.EventContext) {
				switch ec.Event.Kind {
				case messaging.QueueClosing:
					closing <- struct{}{}
				case messaging.QueueReopened:
					reopened <- struct{}{}
				}
			}
			b, ctx := setup(t, cfg)
			owner := register(t, ctx, b, "owner")
			saving := register(t, ctx, b, "saving")
			reader := register(t, ctx, b, "reader")
			id := subscribe(t, ctx, owner, "team", messaging.ChannelOptions{})
			subscribe(t, ctx, saving, "team", messaging.ChannelOptions{})
			subscribe(t, ctx, reader, "team", messaging.ChannelOptions{})
			if _, err := owner.Publish(ctx, id, messaging.Outgoing{Body: "retained"}); err != nil {
				t.Fatal(err)
			}
			var saveErr error
			if reason == "save-failure" {
				saveErr = errors.New("save failed")
			}
			saveDone, releaseSave := reserveChannelBatch(t, ctx, saving, options(), saveErr)
			deletion, cancelDelete := asynchronous(t, ctx, func(c context.Context) error {
				return owner.DeleteQueue(c, id, messaging.DeleteOptions{})
			})
			awaitSignal(t, ctx, closing)
			var want error
			switch reason {
			case "cancel":
				cancelDelete()
				want = context.Canceled
			case "owner-departure":
				if err := b.Unregister(ctx, owner.ID()); err != nil {
					t.Fatal(err)
				}
				want = messaging.ErrUnregistered
			case "save-failure":
				releaseSave()
				if err := result(t, ctx, saveDone); !errors.Is(err, saveErr) {
					t.Fatal("save result:", err)
				}
				want = messaging.ErrNotEmpty
			}
			if err := result(t, ctx, deletion); !errors.Is(err, want) {
				t.Fatalf("rollback %s: %v, want %v", reason, err, want)
			}
			awaitSignal(t, ctx, reopened)
			if q := channelInfo(t, ctx, b, id); q.Closing {
				t.Fatalf("failed deletion left closing fence: %+v", q)
			}
			pendingBodies(t, ctx, reader, "retained")
			if reason != "save-failure" {
				pendingBodies(t, ctx, saving, "retained")
				releaseSave()
				if err := result(t, ctx, saveDone); err != nil {
					t.Fatal(err)
				}
			} else {
				pendingBodies(t, ctx, saving, "retained")
			}
			if _, err := reader.Publish(ctx, id, messaging.Outgoing{Body: "available"}); err != nil {
				t.Fatal("failed deletion did not restore publication:", err)
			}
		})
	}
}

func TestChannelUnsubscribeWaitsOnlyForAffectedSave(t *testing.T) {
	for _, reserved := range []string{"channel", "direct"} {
		t.Run(reserved, func(t *testing.T) {
			admitted := make(chan struct{}, 2)
			cfg := config()
			cfg.Callbacks.Authorize = func(op messaging.OperationContext) error {
				if op.Operation == messaging.UnsubscribeOperation {
					admitted <- struct{}{}
				}
				return messaging.DefaultAuthorize(op)
			}
			b, ctx := setup(t, cfg)
			p := register(t, ctx, b, "publisher")
			a := register(t, ctx, b, "a")
			id := subscribe(t, ctx, a, "team", messaging.ChannelOptions{})
			if reserved == "direct" {
				publish(t, ctx, p, a, "direct-before", messaging.Normal)
			}
			if _, err := p.Publish(ctx, id, messaging.Outgoing{Body: "channel"}); err != nil {
				t.Fatal(err)
			}
			publish(t, ctx, p, a, "direct-after", messaging.Normal)
			opts := options()
			opts.MaxMessages = 1
			saveDone, releaseSave := reserveChannelBatch(t, ctx, a, opts, nil)
			unsubscribe, cancelUnsubscribe := asynchronous(t, ctx, func(c context.Context) error { return a.Unsubscribe(c, id) })
			awaitSignal(t, ctx, admitted)
			if reserved == "channel" {
				cancelUnsubscribe()
				if err := result(t, ctx, unsubscribe); !errors.Is(err, context.Canceled) {
					t.Fatal("unsubscribe removed an active save instead of waiting:", err)
				}
				if q := channelInfo(t, ctx, b, id); q.Subscribers != 1 {
					t.Fatalf("canceled unsubscribe changed membership: %+v", q)
				}
				pendingBodies(t, ctx, a, "channel", "direct-after")
			} else if err := result(t, ctx, unsubscribe); err != nil {
				t.Fatal("unrelated save blocked unsubscribe:", err)
			}
			publish(t, ctx, p, a, "later", messaging.Normal)
			releaseSave()
			if err := result(t, ctx, saveDone); err != nil {
				t.Fatal(err)
			}
			if reserved == "channel" {
				if err := a.Unsubscribe(ctx, id); err != nil {
					t.Fatal(err)
				}
			}
			pendingBodies(t, ctx, a, "direct-after", "later")
			if q := channelInfo(t, ctx, b, id); q.Subscribers != 0 {
				t.Fatalf("unsubscribe failed: %+v", q)
			}
		})
	}
}

func TestChannelDeletionPreservesUnrelatedReservation(t *testing.T) {
	b, ctx := setup(t, config())
	p := register(t, ctx, b, "publisher")
	a := register(t, ctx, b, "a")
	id := subscribe(t, ctx, a, "team", messaging.ChannelOptions{})
	publish(t, ctx, p, a, "reserved", messaging.Normal)
	if _, err := p.Publish(ctx, id, messaging.Outgoing{Body: "discard"}); err != nil {
		t.Fatal(err)
	}
	publish(t, ctx, p, a, "after", messaging.Normal)
	opts := options()
	opts.MaxMessages = 1
	done, release := reserveChannelBatch(t, ctx, a, opts, nil)
	if err := b.DeleteQueue(ctx, id, messaging.DeleteOptions{Discard: true}); err != nil {
		t.Fatal("unrelated reservation blocked deletion:", err)
	}
	pendingBodies(t, ctx, a, "reserved", "after")
	release()
	if err := result(t, ctx, done); err != nil {
		t.Fatal(err)
	}
	pendingBodies(t, ctx, a, "after")
}

func TestChannelDeletionInterruptsWaitingUnsubscribe(t *testing.T) {
	admitted, closing := make(chan struct{}, 1), make(chan struct{}, 1)
	cfg := config()
	cfg.Callbacks.Authorize = func(op messaging.OperationContext) error {
		if op.Operation == messaging.UnsubscribeOperation {
			admitted <- struct{}{}
		}
		return messaging.DefaultAuthorize(op)
	}
	cfg.Callbacks.OnEvent = func(ec messaging.EventContext) {
		if ec.Event.Kind == messaging.QueueClosing {
			closing <- struct{}{}
		}
	}
	b, ctx := setup(t, cfg)
	owner := register(t, ctx, b, "owner")
	a := register(t, ctx, b, "a")
	id := subscribe(t, ctx, owner, "team", messaging.ChannelOptions{})
	subscribe(t, ctx, a, "team", messaging.ChannelOptions{})
	if _, err := owner.Publish(ctx, id, messaging.Outgoing{Body: "saved"}); err != nil {
		t.Fatal(err)
	}
	saveDone, release := reserveChannelBatch(t, ctx, a, options(), nil)
	unsubscribe, _ := asynchronous(t, ctx, func(c context.Context) error { return a.Unsubscribe(c, id) })
	awaitSignal(t, ctx, admitted)
	deletion, cancelDelete := asynchronous(t, ctx, func(c context.Context) error {
		return b.DeleteQueue(c, id, messaging.DeleteOptions{Discard: true})
	})
	awaitSignal(t, ctx, closing)
	if err := result(t, ctx, unsubscribe); !errors.Is(err, messaging.ErrQueueClosing) {
		t.Fatal("unsubscribe committed through deletion fence:", err)
	}
	cancelDelete()
	if err := result(t, ctx, deletion); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if q := channelInfo(t, ctx, b, id); q.Subscribers != 2 {
		t.Fatalf("failed unsubscribe changed membership: %+v", q)
	}
	release()
	if err := result(t, ctx, saveDone); err != nil {
		t.Fatal(err)
	}
}

func TestChannelPublicationRevalidatesDeletedDestination(t *testing.T) {
	entered := make(chan struct{})
	release, open := gate(t)
	defer open()
	cfg := config()
	cfg.Callbacks.PreparePublish = func(pc messaging.PublishContext) (messaging.Outgoing, error) {
		close(entered)
		select {
		case <-release:
		case <-pc.Done():
			return messaging.Outgoing{}, pc.Err()
		}
		return pc.Outgoing, nil
	}
	b, ctx := setup(t, cfg)
	owner := register(t, ctx, b, "owner")
	p := register(t, ctx, b, "publisher")
	id := subscribe(t, ctx, owner, "team", messaging.ChannelOptions{})
	done, _ := asynchronous(t, ctx, func(c context.Context) error {
		_, err := p.Publish(c, id, messaging.Outgoing{Body: "held"})
		return err
	})
	awaitSignal(t, ctx, entered)
	if err := owner.DeleteQueue(ctx, id, messaging.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	newID := subscribe(t, ctx, owner, "team", messaging.ChannelOptions{})
	if newID == id {
		t.Fatal("recreated channel reused ID")
	}
	open()
	if err := result(t, ctx, done); !errors.Is(err, messaging.ErrUnknownQueue) {
		t.Fatal("publication migrated to recreated queue:", err)
	}
	pendingBodies(t, ctx, owner)
}

func TestChannelEventsDescribeEffects(t *testing.T) {
	var mu sync.Mutex
	var events []messaging.Event
	cfg := config()
	cfg.Callbacks.OnEvent = func(ec messaging.EventContext) {
		mu.Lock()
		events = append(events, ec.Event)
		mu.Unlock()
	}
	b, ctx := setup(t, cfg)
	owner := register(t, ctx, b, "owner")
	a := register(t, ctx, b, "a")
	other := register(t, ctx, b, "b")
	id := subscribe(t, ctx, owner, "team", messaging.ChannelOptions{})
	subscribe(t, ctx, owner, "team", messaging.ChannelOptions{})
	subscribe(t, ctx, a, "team", messaging.ChannelOptions{})
	subscribe(t, ctx, other, "team", messaging.ChannelOptions{})
	if _, err := owner.Publish(ctx, id, messaging.Outgoing{Body: "abc"}); err != nil {
		t.Fatal(err)
	}
	if err := a.Unsubscribe(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := owner.DeleteQueue(ctx, id, messaging.DeleteOptions{Discard: true}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	counts := make(map[messaging.EventKind]int)
	for _, e := range events {
		counts[e.Kind]++
		if e.Kind == messaging.Published && (e.Queue != id || e.Count != 2 || e.Bytes != 6 || e.MessageID == "") {
			t.Fatalf("fanout event: %+v", e)
		}
	}
	for kind, want := range map[messaging.EventKind]int{messaging.QueueCreated: 1, messaging.Subscribed: 3, messaging.Unsubscribed: 1, messaging.Published: 1, messaging.QueueDeleted: 1} {
		if counts[kind] != want {
			t.Fatalf("%s events = %d, want %d", kind, counts[kind], want)
		}
	}
}

func TestChannelSubscribeRevalidatesRegistration(t *testing.T) {
	entered := make(chan struct{})
	release, open := gate(t)
	defer open()
	cfg := config()
	cfg.Callbacks.Authorize = func(op messaging.OperationContext) error {
		if op.Operation == messaging.SubscribeOperation && op.AgentID == "held" {
			close(entered)
			select {
			case <-release:
			case <-op.Done():
				return op.Err()
			}
		}
		return messaging.DefaultAuthorize(op)
	}
	b, ctx := setup(t, cfg)
	owner := register(t, ctx, b, "owner")
	held := register(t, ctx, b, "held")
	id := subscribe(t, ctx, owner, "team", messaging.ChannelOptions{})
	done, _ := asynchronous(t, ctx, func(c context.Context) error {
		_, err := held.Subscribe(c, "team", messaging.ChannelOptions{})
		return err
	})
	awaitSignal(t, ctx, entered)
	if err := b.Unregister(ctx, held.ID()); err != nil {
		t.Fatal(err)
	}
	register(t, ctx, b, held.ID())
	open()
	if err := result(t, ctx, done); !errors.Is(err, messaging.ErrUnregistered) {
		t.Fatal("stale subscribe handle committed:", err)
	}
	if q := channelInfo(t, ctx, b, id); q.Subscribers != 1 {
		t.Fatalf("stale handle added membership: %+v", q)
	}
}

func TestChannelSubscribeSnapshotsOptionalEcho(t *testing.T) {
	entered := make(chan struct{})
	release, open := gate(t)
	defer open()
	cfg := config()
	cfg.Callbacks.Authorize = func(op messaging.OperationContext) error {
		if op.Operation == messaging.CreateOperation {
			close(entered)
			select {
			case <-release:
			case <-op.Done():
				return op.Err()
			}
		}
		return messaging.DefaultAuthorize(op)
	}
	b, ctx := setup(t, cfg)
	a := register(t, ctx, b, "a")
	echo := true
	var id messaging.QueueID
	done, _ := asynchronous(t, ctx, func(c context.Context) error {
		var err error
		id, err = a.Subscribe(c, "team", messaging.ChannelOptions{Echo: &echo})
		return err
	})
	awaitSignal(t, ctx, entered)
	echo = false
	open()
	if err := result(t, ctx, done); err != nil {
		t.Fatal(err)
	}
	if q := channelInfo(t, ctx, b, id); !q.Echo {
		t.Fatalf("caller changed snapshotted echo: %+v", q)
	}
}

func TestChannelPanicReleasesOriginalReservation(t *testing.T) {
	closing := make(chan struct{}, 1)
	cfg := config()
	cfg.Callbacks.OnEvent = func(ec messaging.EventContext) {
		if ec.Event.Kind == messaging.QueueClosing {
			closing <- struct{}{}
		}
	}
	b, ctx := setup(t, cfg)
	p := register(t, ctx, b, "publisher")
	a := register(t, ctx, b, "a")
	id := subscribe(t, ctx, a, "team", messaging.ChannelOptions{})
	if _, err := p.Publish(ctx, id, messaging.Outgoing{Body: "original"}); err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	release, open := gate(t)
	defer open()
	saved, _ := asynchronous(t, ctx, func(c context.Context) (err error) {
		defer func() {
			if got := recover(); got != "save panic" {
				err = fmt.Errorf("expected propagated handler panic, got %v", got)
			}
		}()
		_, err = a.Consume(c, options(), func(_ context.Context, batch []messaging.Message) error {
			batch[0] = messaging.Message{ID: "changed", Queue: a.Inbox(), Body: "changed"}
			close(entered)
			<-release
			panic("save panic")
		})
		return err
	})
	awaitSignal(t, ctx, entered)
	deletion, _ := asynchronous(t, ctx, func(c context.Context) error {
		return b.DeleteQueue(c, id, messaging.DeleteOptions{Discard: true})
	})
	awaitSignal(t, ctx, closing)
	pendingBodies(t, ctx, a, "original")
	if q := channelInfo(t, ctx, b, id); !q.Closing {
		t.Fatal("handler snapshot mutation invalidated reservation")
	}
	open()
	if err := result(t, ctx, saved); err != nil {
		t.Fatal(err)
	}
	if err := result(t, ctx, deletion); err != nil {
		t.Fatal("panic did not release deletion waiter:", err)
	}
	pendingBodies(t, ctx, a)
	publish(t, ctx, p, a, "still usable", messaging.Unspecified)
	if n, err := a.Consume(ctx, options(), func(context.Context, []messaging.Message) error { return nil }); err != nil || n != 1 {
		t.Fatalf("panic retained busy state: %d %v", n, err)
	}
}

func TestChannelReopenWakesWaitingConsume(t *testing.T) {
	closing := make(chan struct{}, 1)
	consumeAdmitted := make(chan struct{}, 2)
	cfg := config()
	cfg.Callbacks.Authorize = func(op messaging.OperationContext) error {
		if op.Operation == messaging.ConsumeOperation && op.AgentID == "reader" {
			consumeAdmitted <- struct{}{}
		}
		return messaging.DefaultAuthorize(op)
	}
	cfg.Callbacks.OnEvent = func(ec messaging.EventContext) {
		if ec.Event.Kind == messaging.QueueClosing {
			closing <- struct{}{}
		}
	}
	b, ctx := setup(t, cfg)
	p := register(t, ctx, b, "publisher")
	saving := register(t, ctx, b, "saving")
	reader := register(t, ctx, b, "reader")
	id := subscribe(t, ctx, saving, "team", messaging.ChannelOptions{})
	subscribe(t, ctx, reader, "team", messaging.ChannelOptions{})
	if _, err := p.Publish(ctx, id, messaging.Outgoing{Body: "channel"}); err != nil {
		t.Fatal(err)
	}
	saveDone, releaseSave := reserveChannelBatch(t, ctx, saving, options(), nil)
	deletion, cancelDelete := asynchronous(t, ctx, func(c context.Context) error {
		return b.DeleteQueue(c, id, messaging.DeleteOptions{Discard: true})
	})
	awaitSignal(t, ctx, closing)
	if n, err := reader.Consume(ctx, options(), func(context.Context, []messaging.Message) error {
		t.Error("closing head became reservable")
		return nil
	}); err != nil || n != 0 {
		t.Fatalf("closing head immediate read: %d %v", n, err)
	}
	awaitSignal(t, ctx, consumeAdmitted)
	opts := options()
	opts.Wait = true
	waiting, _ := asynchronous(t, ctx, func(c context.Context) error {
		n, err := reader.Consume(c, opts, func(_ context.Context, batch []messaging.Message) error {
			if len(batch) != 1 || batch[0].Queue != id || batch[0].Body != "channel" {
				return fmt.Errorf("wrong reopened batch: %+v", batch)
			}
			return nil
		})
		if err == nil && n != 1 {
			return fmt.Errorf("reopened consume count: %d", n)
		}
		return err
	})
	awaitSignal(t, ctx, consumeAdmitted)
	cancelDelete()
	if err := result(t, ctx, deletion); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := result(t, ctx, waiting); err != nil {
		t.Fatal("consumer did not wake on reopen:", err)
	}
	releaseSave()
	if err := result(t, ctx, saveDone); err != nil {
		t.Fatal(err)
	}
}

func TestChannelShutdownCancelsRemovalWaitersAndJoinsSave(t *testing.T) {
	unsubscribed, closing := make(chan struct{}, 1), make(chan struct{}, 1)
	cfg := config()
	cfg.Callbacks.Authorize = func(op messaging.OperationContext) error {
		if op.Operation == messaging.UnsubscribeOperation {
			unsubscribed <- struct{}{}
		}
		return messaging.DefaultAuthorize(op)
	}
	cfg.Callbacks.OnEvent = func(ec messaging.EventContext) {
		if ec.Event.Kind == messaging.QueueClosing {
			closing <- struct{}{}
		}
	}
	b, ctx := setup(t, cfg)
	p := register(t, ctx, b, "publisher")
	a := register(t, ctx, b, "a")
	first := subscribe(t, ctx, a, "first", messaging.ChannelOptions{})
	second := subscribe(t, ctx, a, "second", messaging.ChannelOptions{})
	for _, id := range []messaging.QueueID{first, second} {
		if _, err := p.Publish(ctx, id, messaging.Outgoing{Body: "save"}); err != nil {
			t.Fatal(err)
		}
	}
	entered := make(chan struct{})
	release, open := gate(t)
	defer open()
	saving, _ := asynchronous(t, ctx, func(c context.Context) error {
		n, err := a.Consume(c, options(), func(context.Context, []messaging.Message) error {
			close(entered)
			<-release
			return nil
		})
		if err == nil && n != 2 {
			return fmt.Errorf("saved count after shutdown: %d", n)
		}
		return err
	})
	awaitSignal(t, ctx, entered)
	unsubscribe, _ := asynchronous(t, ctx, func(c context.Context) error { return a.Unsubscribe(c, second) })
	awaitSignal(t, ctx, unsubscribed)
	deletion, _ := asynchronous(t, ctx, func(c context.Context) error { return b.DeleteQueue(c, first, messaging.DeleteOptions{Discard: true}) })
	awaitSignal(t, ctx, closing)
	short, cancel := context.WithCancel(ctx)
	cancel()
	if err := b.Close(short); !errors.Is(err, context.Canceled) {
		t.Fatal("Close did not wait for blocked save:", err)
	}
	for _, waiter := range []<-chan error{unsubscribe, deletion} {
		if err := result(t, ctx, waiter); !errors.Is(err, messaging.ErrClosed) {
			t.Fatal("shutdown did not cancel removal waiter:", err)
		}
	}
	open()
	if err := result(t, ctx, saving); err != nil {
		t.Fatal("successful save was undone by shutdown:", err)
	}
	if err := b.Close(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestChannelUnsubscribeDoesNotWaitForEmptyConsume(t *testing.T) {
	admitted := make(chan struct{}, 1)
	cfg := config()
	cfg.Callbacks.Authorize = func(op messaging.OperationContext) error {
		if op.Operation == messaging.ConsumeOperation {
			admitted <- struct{}{}
		}
		return messaging.DefaultAuthorize(op)
	}
	b, ctx := setup(t, cfg)
	a := register(t, ctx, b, "a")
	id := subscribe(t, ctx, a, "team", messaging.ChannelOptions{})
	opts := options()
	opts.Wait = true
	waiting, cancel := asynchronous(t, ctx, func(c context.Context) error {
		_, err := a.Consume(c, opts, func(context.Context, []messaging.Message) error {
			return errors.New("empty channel produced a message")
		})
		return err
	})
	awaitSignal(t, ctx, admitted)
	if err := a.Unsubscribe(ctx, id); err != nil {
		t.Fatal("empty consumer blocked unsubscribe:", err)
	}
	if q := channelInfo(t, ctx, b, id); q.Subscribers != 0 {
		t.Fatalf("empty waiter retained membership: %+v", q)
	}
	cancel()
	if err := result(t, ctx, waiting); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
