package broker_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/code/broker"
	"github.com/tfukaza/zenloop/code/brokerclient"
	"github.com/tfukaza/zenloop/sdk/messaging"
)

func holdChannelSave(t *testing.T, a messaging.Agent, opts messaging.ReadOptions, failure error) (<-chan error, func()) {
	t.Helper()
	entered := make(chan struct{})
	release, open := unblock(t)
	done := make(chan error, 1)
	joined := make(chan struct{})
	go func() {
		defer close(joined)
		_, err := a.Consume(t.Context(), opts, func(c context.Context, ms []messaging.Message) error {
			if len(ms) == 0 {
				return errors.New("empty reserved batch")
			}
			close(entered)
			select {
			case <-release:
				return failure
			case <-c.Done():
				return c.Err()
			}
		})
		done <- err
	}()
	t.Cleanup(func() {
		open()
		select {
		case <-joined:
		case <-time.After(8 * time.Second):
			t.Error("save did not join")
		}
	})
	await(t, entered)
	return done, open
}
func channelEvents(kind messaging.EventKind) (chan struct{}, func(messaging.EventContext)) {
	signal := make(chan struct{}, 16)
	return signal, func(ec messaging.EventContext) {
		if ec.Event.Kind == kind {
			signal <- struct{}{}
		}
	}
}

func TestChannelDeleteFenceAndFIFOContract(t *testing.T) {
	for _, backend := range []string{"embedded", "remote"} {
		t.Run(backend, func(t *testing.T) {
			closing, observe := channelEvents(messaging.QueueClosing)
			cfg := queueConfig()
			cfg.Callbacks.OnEvent = observe
			b := contractBroker(t, backend, cfg)
			lead := registered(t, b, "lead")
			saving := registered(t, b, "saving")
			reader := registered(t, b, "reader")
			id := channelSubscribe(t, saving, "team", messaging.ChannelOptions{Urgency: messaging.Urgent})
			channelSubscribe(t, reader, "team", messaging.ChannelOptions{})
			published(t, lead, reader.Inbox(), "before", messaging.Urgent)
			broadcast(t, lead, id, "channel", 2)
			published(t, lead, reader.Inbox(), "after", messaging.Urgent)
			published(t, lead, reader.Inbox(), "normal", messaging.Normal)
			saved, release := holdChannelSave(t, saving, readOptions(), nil)
			deleted := make(chan error, 1)
			go func() { deleted <- b.DeleteQueue(t.Context(), id, messaging.DeleteOptions{Discard: true}) }()
			await(t, closing)
			if !queueInfo(t, b, id).Closing {
				t.Fatal("delete did not fence")
			}
			channelBodies(t, reader, "before", "channel", "after", "normal")
			if _, err := lead.Publish(t.Context(), id, messaging.Outgoing{Body: "late"}); !errors.Is(err, messaging.ErrQueueClosing) {
				t.Fatal("publish closing", err)
			}
			if _, err := lead.Subscribe(t.Context(), "team", messaging.ChannelOptions{}); !errors.Is(err, messaging.ErrQueueClosing) {
				t.Fatal("subscribe closing", err)
			}
			if err := reader.Unsubscribe(t.Context(), id); !errors.Is(err, messaging.ErrQueueClosing) {
				t.Fatal("unsubscribe closing", err)
			}
			if err := b.DeleteQueue(t.Context(), id, messaging.DeleteOptions{Discard: true}); !errors.Is(err, messaging.ErrQueueClosing) {
				t.Fatal("competing delete", err)
			}
			if n, err := reader.Consume(t.Context(), readOptions(), func(_ context.Context, ms []messaging.Message) error {
				if len(ms) != 1 || ms[0].Body != "before" {
					return fmt.Errorf("wrong prefix %+v", ms)
				}
				return nil
			}); n != 1 || err != nil {
				t.Fatalf("prefix %d %v", n, err)
			}
			if n, err := reader.Consume(t.Context(), readOptions(), func(context.Context, []messaging.Message) error { return errors.New("crossed closing head") }); n != 0 || err != nil {
				t.Fatalf("closing head %d %v", n, err)
			}
			resumed := make(chan error, 1)
			go func() {
				opts := readOptions()
				opts.Wait = true
				n, err := reader.Consume(t.Context(), opts, func(_ context.Context, ms []messaging.Message) error {
					if len(ms) != 2 || ms[0].Body != "after" || ms[1].Body != "normal" {
						return fmt.Errorf("resumed prefix %+v", ms)
					}
					return nil
				})
				if err == nil && n != 2 {
					err = fmt.Errorf("read %d", n)
				}
				resumed <- err
			}()
			release()
			if err := doneError(t, saved); err != nil {
				t.Fatal(err)
			}
			if err := doneError(t, deleted); err != nil {
				t.Fatal(err)
			}
			if err := doneError(t, resumed); err != nil {
				t.Fatal(err)
			}
			channelBodies(t, reader)
		})
	}
}

func TestChannelDeleteRollbackContract(t *testing.T) {
	for _, backend := range []string{"embedded", "remote"} {
		for _, reason := range []string{"cancel", "owner-unregister", "not-empty"} {
			t.Run(backend+"/"+reason, func(t *testing.T) {
				closing, observe := channelEvents(messaging.QueueClosing)
				reopened, observeReopen := channelEvents(messaging.QueueReopened)
				cfg := queueConfig()
				cfg.Callbacks.OnEvent = func(ec messaging.EventContext) { observe(ec); observeReopen(ec) }
				b := contractBroker(t, backend, cfg)
				owner := registered(t, b, "owner")
				saving := registered(t, b, "saving")
				reader := registered(t, b, "reader")
				id := channelSubscribe(t, owner, "team", messaging.ChannelOptions{})
				channelSubscribe(t, saving, "team", messaging.ChannelOptions{})
				channelSubscribe(t, reader, "team", messaging.ChannelOptions{})
				broadcast(t, owner, id, "retained", 2)
				saveFailure := errors.New("failed save")
				saved, release := holdChannelSave(t, saving, readOptions(), saveFailure)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				done := make(chan error, 1)
				go func() { done <- owner.DeleteQueue(ctx, id, messaging.DeleteOptions{}) }()
				await(t, closing)
				var want error
				switch reason {
				case "cancel":
					cancel()
					want = context.Canceled
				case "owner-unregister":
					if err := b.Unregister(t.Context(), owner.ID()); err != nil {
						t.Fatal(err)
					}
					want = messaging.ErrUnregistered
				case "not-empty":
					release()
					if err := doneError(t, saved); !errors.Is(err, saveFailure) {
						t.Fatal(err)
					}
					want = messaging.ErrNotEmpty
				}
				if err := doneError(t, done); !errors.Is(err, want) {
					t.Fatalf("delete rollback %v want %v", err, want)
				}
				await(t, reopened)
				if q := queueInfo(t, b, id); q.Closing {
					t.Fatalf("failed delete left fence %+v", q)
				}
				channelBodies(t, reader, "retained")
				channelBodies(t, saving, "retained")
				if reason != "not-empty" {
					release()
					if err := doneError(t, saved); !errors.Is(err, saveFailure) {
						t.Fatal(err)
					}
				}
			})
		}
	}
}

func TestChannelUnsubscribeReservationContract(t *testing.T) {
	for _, backend := range []string{"embedded", "remote"} {
		for _, affected := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/affected=%t", backend, affected), func(t *testing.T) {
				admitted := make(chan struct{}, 1)
				cfg := queueConfig()
				cfg.Callbacks.Authorize = func(op messaging.OperationContext) error {
					if op.Operation == messaging.UnsubscribeOperation {
						select {
						case admitted <- struct{}{}:
						default:
						}
					}
					return messaging.DefaultAuthorize(op)
				}
				b := contractBroker(t, backend, cfg)
				lead := registered(t, b, "lead")
				a := registered(t, b, "a")
				id := channelSubscribe(t, a, "team", messaging.ChannelOptions{})
				if !affected {
					published(t, lead, a.Inbox(), "reserved direct", messaging.Normal)
				}
				broadcast(t, lead, id, "channel", 1)
				published(t, lead, a.Inbox(), "after", messaging.Normal)
				opts := readOptions()
				opts.MaxMessages = 1
				saved, release := holdChannelSave(t, a, opts, nil)
				result := make(chan error, 1)
				go func() { result <- a.Unsubscribe(t.Context(), id) }()
				await(t, admitted)
				if affected {
					release()
					if err := doneError(t, saved); err != nil {
						t.Fatal(err)
					}
					if err := doneError(t, result); err != nil {
						t.Fatal(err)
					}
				} else {
					if err := doneError(t, result); err != nil {
						t.Fatal("unrelated save blocked unsubscribe:", err)
					}
					release()
					if err := doneError(t, saved); err != nil {
						t.Fatal(err)
					}
				}
				channelBodies(t, a, "after")
				if queueInfo(t, b, id).Subscribers != 0 {
					t.Fatal("membership retained")
				}
				if err := a.Unsubscribe(t.Context(), id); err != nil {
					t.Fatal("idempotent unsubscribe", err)
				}
			})
		}
	}
}

func TestHealthyChannelWaitOutlivesRecoveryAndDoesNotPoll(t *testing.T) {
	g := startBroker(t, nil)
	proxy := newFaultProxy(t, g)
	c, err := brokerclient.New(t.Context(), brokerclient.Config{SocketPath: proxy.socket, Namespace: g.cfg.Namespace, RecoveryTimeout: 250 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	owner := registered(t, c, "owner")
	worker := registered(t, c, "worker")
	lead := registered(t, c, "lead")
	id := channelSubscribe(t, owner, "team", messaging.ChannelOptions{})
	channelSubscribe(t, worker, "team", messaging.ChannelOptions{})
	broadcast(t, lead, id, "save", 2)
	saved, release := holdChannelSave(t, worker, readOptions(), nil)
	ownerSaved, releaseOwner := holdChannelSave(t, owner, readOptions(), nil)
	begin := proxy.arm(t, "begin_delete", true)
	begin.pass = true
	result := make(chan error, 1)
	go func() { result <- owner.DeleteQueue(t.Context(), id, messaging.DeleteOptions{Discard: true}) }()
	await(t, begin.reached)
	finish := proxy.arm(t, "finish_channel", true)
	finish.pass = true
	begin.once.Do(func() { close(begin.release) })
	releaseOwner()
	await(t, finish.reached)
	if finish.result.Code != "" || !finish.result.Pending {
		t.Fatalf("not waiting after fence %+v", finish.result)
	}
	before := proxy.controlCalls.Load()
	finish.once.Do(func() { close(finish.release) })
	if err := doneError(t, ownerSaved); err != nil {
		t.Fatal(err)
	}
	timer := time.NewTimer(750 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-timer.C:
	case err := <-result:
		t.Fatalf("healthy deletion ended early %v", err)
	}
	if got := proxy.controlCalls.Load(); got != before {
		t.Fatalf("blocked lifecycle generated control traffic: %d -> %d", before, got)
	}
	release()
	if err := doneError(t, saved); err != nil {
		t.Fatal(err)
	}
	if err := doneError(t, result); err != nil {
		t.Fatal(err)
	}
}

func TestChannelLifecycleCapacity(t *testing.T) {
	closing, observe := channelEvents(messaging.QueueClosing)
	reopened, observeReopen := channelEvents(messaging.QueueReopened)
	g := startBroker(t, func(c *broker.Config) {
		c.MaxPendingChannelOperations = 1
		c.Messaging.Callbacks.OnEvent = func(ec messaging.EventContext) { observe(ec); observeReopen(ec) }
	})
	c := g.client(t)
	owner := registered(t, c, "owner")
	saving := registered(t, c, "saving")
	secondSaving := registered(t, c, "second-saving")
	first := channelSubscribe(t, owner, "first", messaging.ChannelOptions{})
	second := channelSubscribe(t, owner, "second", messaging.ChannelOptions{})
	channelSubscribe(t, saving, "first", messaging.ChannelOptions{})
	channelSubscribe(t, secondSaving, "second", messaging.ChannelOptions{})
	broadcast(t, owner, first, "held", 1)
	broadcast(t, owner, second, "second-held", 1)
	saved, release := holdChannelSave(t, saving, readOptions(), nil)
	secondSaved, releaseSecond := holdChannelSave(t, secondSaving, readOptions(), nil)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	deleted := make(chan error, 1)
	go func() { deleted <- owner.DeleteQueue(ctx, first, messaging.DeleteOptions{Discard: true}) }()
	await(t, closing)
	if err := owner.DeleteQueue(t.Context(), second, messaging.DeleteOptions{}); !errors.Is(err, messaging.ErrFull) {
		t.Fatal("lifecycle limit", err)
	}
	if queueInfo(t, c, second).Closing {
		t.Fatal("rejected operation fenced second channel")
	}
	cancel()
	if err := doneError(t, deleted); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	await(t, reopened)
	_ = queueInfo(t, c, first)
	release()
	if err := doneError(t, saved); err != nil {
		t.Fatal(err)
	}
	secondDeleted := make(chan error, 1)
	go func() { secondDeleted <- owner.DeleteQueue(t.Context(), second, messaging.DeleteOptions{}) }()
	await(t, closing)
	releaseSecond()
	if err := doneError(t, secondSaved); err != nil {
		t.Fatal(err)
	}
	if err := doneError(t, secondDeleted); err != nil {
		t.Fatal("capacity did not recover", err)
	}
}

func TestDeleteRestartResumesSameClientSave(t *testing.T) {
	for _, crash := range []string{"service", "valkey"} {
		t.Run(crash, func(t *testing.T) {
			g := startBroker(t, nil)
			var process interface{ Kill() error }
			var wait func() error
			if crash == "service" {
				cmd := crashableService(t, g)
				process = cmd.Process
				wait = cmd.Wait
			}
			proxy := newFaultProxy(t, g)
			c := remoteClient(t, proxy.socket, g.cfg.Namespace)
			owner := registered(t, c, "owner")
			worker := registered(t, c, "worker")
			id := channelSubscribe(t, owner, "team", messaging.ChannelOptions{})
			channelSubscribe(t, worker, "team", messaging.ChannelOptions{})
			broadcast(t, owner, id, "once", 1)
			release, open := unblock(t)
			entered := make(chan struct{})
			saved := make(chan error, 1)
			var calls atomic.Int32
			go func() {
				_, err := worker.Consume(t.Context(), readOptions(), func(_ context.Context, ms []messaging.Message) error {
					calls.Add(1)
					if len(ms) != 1 || ms[0].Body != "once" {
						return errors.New("wrong saved batch")
					}
					close(entered)
					<-release
					return nil
				})
				saved <- err
			}()
			await(t, entered)
			// A protocol fault gate observes the durable fence even in the subprocess.
			// The ordinary callback channel is used only by the in-process Valkey case.
			deleted := make(chan error, 1)
			begin := proxy.arm(t, "begin_delete", true)
			begin.pass = true
			go func() { deleted <- owner.DeleteQueue(t.Context(), id, messaging.DeleteOptions{Discard: true}) }()
			await(t, begin.reached)
			begin.once.Do(func() { close(begin.release) })
			if !queueInfo(t, c, id).Closing {
				t.Fatal("delete did not enter closing state")
			}
			if crash == "service" {
				if err := process.Kill(); err != nil {
					t.Fatal(err)
				}
				if err := wait(); err == nil {
					t.Fatal("service helper was not killed")
				}
			} else {
				killValkey(t, g)
				g.stop(t)
			}
			g.start(t)
			open()
			if err := doneError(t, saved); err != nil {
				t.Fatal(err)
			}
			if err := doneError(t, deleted); err != nil {
				t.Fatal(err)
			}
			if calls.Load() != 1 {
				t.Fatalf("handler repeated %d", calls.Load())
			}
			channelBodies(t, worker)
		})
	}
}

func killValkey(t *testing.T, g *brokerFixture) {
	t.Helper()
	p, err := os.FindProcess(valkeyPID(t, g))
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Kill(); err != nil {
		t.Fatal(err)
	}
}

func TestImmediateUnreadDeleteReopensChannel(t *testing.T) {
	for _, backend := range []string{"embedded", "remote"} {
		t.Run(backend, func(t *testing.T) {
			b := contractBroker(t, backend, queueConfig())
			owner := registered(t, b, "owner")
			reader := registered(t, b, "reader")
			id := channelSubscribe(t, owner, "team", messaging.ChannelOptions{})
			channelSubscribe(t, reader, "team", messaging.ChannelOptions{})
			broadcast(t, owner, id, "retained", 1)
			if err := owner.DeleteQueue(t.Context(), id, messaging.DeleteOptions{}); !errors.Is(err, messaging.ErrNotEmpty) {
				t.Fatal("unread deletion", err)
			}
			if q := queueInfo(t, b, id); q.Closing {
				t.Fatal("rejected immediate delete left fence")
			}
			broadcast(t, owner, id, "available", 1)
			channelBodies(t, reader, "retained", "available")
			if n, err := reader.Consume(t.Context(), readOptions(), func(context.Context, []messaging.Message) error { return nil }); n != 2 || err != nil {
				t.Fatalf("read after rollback %d %v", n, err)
			}
			if err := owner.DeleteQueue(t.Context(), id, messaging.DeleteOptions{}); err != nil {
				t.Fatal("empty delete after rollback", err)
			}
		})
	}
}

func TestCanceledUnsubscribePreservesMembershipAndUnread(t *testing.T) {
	g := startBroker(t, nil)
	proxy := newFaultProxy(t, g)
	c := remoteClient(t, proxy.socket, g.cfg.Namespace)
	a := registered(t, c, "a")
	lead := registered(t, c, "lead")
	id := channelSubscribe(t, a, "team", messaging.ChannelOptions{})
	broadcast(t, lead, id, "retained", 1)
	failure := errors.New("not saved")
	saved, release := holdChannelSave(t, a, readOptions(), failure)
	begin := proxy.arm(t, "begin_unsubscribe", true)
	begin.pass = true
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	left := make(chan error, 1)
	go func() { left <- a.Unsubscribe(ctx, id) }()
	await(t, begin.reached)
	if !begin.result.Pending {
		t.Fatalf("leave did not wait for affected save %+v", begin.result)
	}
	abort := proxy.arm(t, "cancel_channel", true)
	abort.pass = true
	cancel()
	begin.once.Do(func() { close(begin.release) })
	if err := doneError(t, left); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	await(t, abort.reached)
	abort.once.Do(func() { close(abort.release) })
	if q := queueInfo(t, c, id); q.Subscribers != 1 {
		t.Fatalf("canceled leave changed membership %+v", q)
	}
	channelBodies(t, a, "retained")
	release()
	if err := doneError(t, saved); !errors.Is(err, failure) {
		t.Fatal(err)
	}
	channelBodies(t, a, "retained")
	if err := a.Unsubscribe(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	channelBodies(t, a)
}
