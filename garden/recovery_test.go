package garden_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/garden"
	"github.com/tfukaza/zenloop/internal/messagingwire"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/messaging/remote"
)

func TestLostMutationReplies(t *testing.T) {
	var afterCalls atomic.Int32
	g := startGarden(t, func(c *garden.Config) {
		c.Messaging.Callbacks.AfterPublish = func(c messaging.PublishResultContext) {
			if c.Err != nil || c.Receipt.MessageID == "" {
				t.Errorf("after commit: %+v", c)
			}
			afterCalls.Add(1)
		}
	})
	proxy := newFaultProxy(t, g)
	c := remoteClient(t, proxy.socket, g.cfg.Namespace)
	a := registered(t, c, "a")
	fault := proxy.arm(t, "publish", false)
	receipt := published(t, a, a.Inbox(), "once", messaging.Normal)
	await(t, fault.reached)
	if afterCalls.Load() != 1 {
		t.Fatalf("publication observer replayed: %d", afterCalls.Load())
	}
	ms := pending(t, a)
	if len(ms) != 1 || ms[0].ID != receipt.MessageID {
		t.Fatalf("duplicate or unstable publication: %+v", ms)
	}
	fault = proxy.arm(t, "commit_consume", false)
	var saves atomic.Int32
	n, err := a.Consume(t.Context(), readOptions(), func(_ context.Context, ms []messaging.Message) error {
		saves.Add(1)
		if len(ms) != 1 || ms[0].ID != receipt.MessageID {
			return fmt.Errorf("wrong save: %+v", ms)
		}
		return nil
	})
	if err != nil || n != 1 || saves.Load() != 1 {
		t.Fatalf("commit recovery: n=%d saves=%d err=%v", n, saves.Load(), err)
	}
	await(t, fault.reached)
	if ms := pending(t, a); len(ms) != 0 {
		t.Fatalf("commit not reconciled: %+v", ms)
	}
}

func TestCanceledConsumerReplyReleasesReservation(t *testing.T) {
	for _, kind := range []string{"begin_consume", "read_consume"} {
		t.Run(kind, func(t *testing.T) {
			g := startGarden(t, nil)
			proxy := newFaultProxy(t, g)
			c := remoteClient(t, proxy.socket, g.cfg.Namespace)
			a := registered(t, c, "a")
			var first, fault *responseFault
			if kind == "read_consume" {
				first = proxy.arm(t, "begin_consume", true)
				first.pass = true
			} else {
				published(t, a, a.Inbox(), "retained", messaging.Normal)
				fault = proxy.arm(t, kind, true)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			go func() {
				opts := readOptions()
				opts.Wait = kind == "read_consume"
				_, err := a.Consume(ctx, opts, func(context.Context, []messaging.Message) error { return errors.New("canceled handler ran") })
				done <- err
			}()
			if first != nil {
				await(t, first.reached)
				sender := registered(t, g.client(t), "sender")
				published(t, sender, a.Inbox(), "retained", messaging.Normal)
				fault = proxy.arm(t, kind, true)
				first.once.Do(func() { close(first.release) })
			}
			await(t, fault.reached)
			abort := proxy.arm(t, "abort_consume", true)
			abort.pass = true
			cancel()
			fault.once.Do(func() { close(fault.release) })
			await(t, abort.reached)
			assertConsumeAwaitingCleanup(t, done)
			abort.once.Do(func() { close(abort.release) })
			if err := doneError(t, done); !errors.Is(err, context.Canceled) {
				t.Fatalf("cancellation: %v", err)
			}
			if ms := pending(t, a); len(ms) != 1 || ms[0].Body != "retained" {
				t.Fatalf("canceled reservation changed pending message: %+v", ms)
			}
			n, err := a.Consume(t.Context(), readOptions(), func(_ context.Context, ms []messaging.Message) error {
				if len(ms) != 1 || ms[0].Body != "retained" {
					return fmt.Errorf("wrong retained batch: %+v", ms)
				}
				return nil
			})
			if n != 1 || err != nil {
				t.Fatalf("leaked reservation after %s: %d %v", kind, n, err)
			}
		})
	}
}

func TestRawOperationReplayAndOwnership(t *testing.T) {
	g := startGarden(t, nil)
	opened := rawOpen(t, g)
	req := credentials(g, opened, 1, "register")
	req.AgentID = []byte("a")
	first := rawCall(t, g.cfg.SocketPath, messagingwire.OperationPath, req)
	if first.Code != "" || first.Inbox == "" {
		t.Fatalf("register: %+v", first)
	}
	duplicate := rawCall(t, g.cfg.SocketPath, messagingwire.OperationPath, req)
	if !reflect.DeepEqual(first, duplicate) {
		t.Fatalf("replayed outcome: %+v / %+v", first, duplicate)
	}
	changed := req
	changed.AgentID = []byte("altered")
	if result := rawCall(t, g.cfg.SocketPath, messagingwire.OperationPath, changed); result.Code == "" {
		t.Fatal("changed replay accepted")
	}
	other := rawOpen(t, g)
	foreign := credentials(g, other, 1, "publish")
	foreign.AgentID = []byte("a")
	foreign.Inbox = first.Inbox
	foreign.Queue = first.Inbox
	foreign.Outgoing = messagingwire.Outgoing{Body: []byte("forged")}
	if r := rawCall(t, g.cfg.SocketPath, messagingwire.OperationPath, foreign); r.Code == "" {
		t.Fatal("foreign session impersonated registration")
	}
	req = credentials(g, opened, 2, "publish")
	req.AgentID = []byte("a")
	req.Inbox = first.Inbox
	req.Queue = first.Inbox
	req.Outgoing = messagingwire.Outgoing{Body: []byte("only once")}
	publication := rawCall(t, g.cfg.SocketPath, messagingwire.OperationPath, req)
	if publication.Code != "" || publication.Receipt.MessageID == "" {
		t.Fatalf("publication: %+v", publication)
	}
	if again := rawCall(t, g.cfg.SocketPath, messagingwire.OperationPath, req); !reflect.DeepEqual(again, publication) {
		t.Fatalf("publication replay: %+v", again)
	}
	old := credentials(g, opened, 1, "register")
	old.AgentID = []byte("a")
	if r := rawCall(t, g.cfg.SocketPath, messagingwire.OperationPath, old); r.Code == "" {
		t.Fatal("retired sequence executed again")
	}
	req = credentials(g, opened, 3, "peek")
	req.AgentID = []byte("a")
	req.Inbox = first.Inbox
	req.Read = readOptions()
	if r := rawCall(t, g.cfg.SocketPath, messagingwire.OperationPath, req); r.Code != "" || len(r.Messages) != 1 || r.Messages[0].ID != publication.Receipt.MessageID {
		t.Fatalf("replay duplicated queue: %+v", r)
	}
	req = credentials(g, opened, messagingwire.MaxSequence+1, "register")
	req.AgentID = []byte("overflow")
	if r := rawCall(t, g.cfg.SocketPath, messagingwire.OperationPath, req); r.Code == "" {
		t.Fatal("imprecise overflowing sequence accepted")
	}
}

func TestRawResolveOnlyDoesNotPublish(t *testing.T) {
	g := startGarden(t, nil)
	opened := rawOpen(t, g)
	req := credentials(g, opened, 1, "register")
	req.AgentID = []byte("a")
	registered := rawCall(t, g.cfg.SocketPath, messagingwire.OperationPath, req)
	if registered.Code != "" {
		t.Fatal(registered.Code)
	}
	req = credentials(g, opened, 2, "publish")
	req.AgentID = []byte("a")
	req.Inbox = registered.Inbox
	req.Queue = registered.Inbox
	req.Outgoing.Body = []byte("must never arrive")
	req.ResolveOnly = true
	canceled := rawCall(t, g.cfg.SocketPath, messagingwire.OperationPath, req)
	if !errors.Is(canceled.Error(), context.Canceled) {
		t.Fatalf("unapplied cancellation: %+v", canceled)
	}
	req.ResolveOnly = false
	if again := rawCall(t, g.cfg.SocketPath, messagingwire.OperationPath, req); !reflect.DeepEqual(again, canceled) {
		t.Fatalf("canceled operation executed: %+v", again)
	}
	req = credentials(g, opened, 3, "peek")
	req.AgentID = []byte("a")
	req.Inbox = registered.Inbox
	req.Read = readOptions()
	if r := rawCall(t, g.cfg.SocketPath, messagingwire.OperationPath, req); r.Code != "" || len(r.Messages) != 0 {
		t.Fatalf("canceled publish retained: %+v", r)
	}
}

func TestServiceProcessCrashResumesActiveSave(t *testing.T) {
	g := startGarden(t, nil)
	process := crashableService(t, g)
	c := g.client(t)
	a := registered(t, c, "a")
	r := published(t, a, a.Inbox(), "durable", messaging.Normal)
	entered := make(chan struct{})
	release, open := unblock(t)
	done := make(chan error, 1)
	var saves atomic.Int32
	go func() {
		n, err := a.Consume(t.Context(), readOptions(), func(_ context.Context, ms []messaging.Message) error {
			saves.Add(1)
			if len(ms) != 1 || ms[0].ID != r.MessageID {
				return errors.New("wrong durable reservation")
			}
			close(entered)
			<-release
			return nil
		})
		if err == nil && n != 1 {
			err = fmt.Errorf("consumed %d", n)
		}
		done <- err
	}()
	await(t, entered)
	if err := process.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := process.Wait(); err == nil {
		t.Fatal("helper was not killed")
	}
	g.start(t)
	open()
	if err := doneError(t, done); err != nil {
		t.Fatal(err)
	}
	if saves.Load() != 1 {
		t.Fatalf("handler replayed %d times", saves.Load())
	}
	if ms := pending(t, a); len(ms) != 0 {
		t.Fatalf("saved message replayed after restart: %+v", ms)
	}
	published(t, a, a.Inbox(), "still registered", messaging.Normal)
}

func TestValkeyCrashRestoresAcknowledgedPublication(t *testing.T) {
	g := startGarden(t, nil)
	c := g.client(t)
	a := registered(t, c, "a")
	r := published(t, a, a.Inbox(), "persist before reply", messaging.Normal)
	pid := valkeyPID(t, g)
	p, err := os.FindProcess(pid)
	if err != nil {
		t.Fatal(err)
	}
	if err = p.Kill(); err != nil {
		t.Fatal(err)
	}
	g.stop(t)
	g.start(t)
	ms := pending(t, a)
	if len(ms) != 1 || ms[0].ID != r.MessageID || ms[0].Body != "persist before reply" || ms[0].Queue != a.Inbox() {
		t.Fatalf("acknowledged state lost: %+v", ms)
	}
}

func TestCloseOneClientPreservesAnother(t *testing.T) {
	g := startGarden(t, nil)
	leadClient := g.client(t)
	workerClient := g.client(t)
	lead := registered(t, leadClient, "lead")
	worker := registered(t, workerClient, "worker")
	r := published(t, lead, worker.Inbox(), "survives publisher", messaging.Unspecified)
	if err := leadClient.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if ms := pending(t, worker); len(ms) != 1 || ms[0].ID != r.MessageID {
		t.Fatalf("client close affected recipient: %+v", ms)
	}
	if _, err := lead.Publish(t.Context(), worker.Inbox(), messaging.Outgoing{}); !errors.Is(err, messaging.ErrClosed) {
		t.Fatalf("closed client: %v", err)
	}
	id := channelSubscribe(t, worker, "team", messaging.ChannelOptions{})
	if qs, err := worker.Queues(t.Context()); err != nil || len(qs) != 1 || qs[0].ID != id {
		t.Fatalf("channel discovery after other client closed: %+v %v", qs, err)
	}
	if err := worker.DeleteQueue(t.Context(), id, messaging.DeleteOptions{}); err != nil {
		t.Fatalf("channel deletion after other client closed: %v", err)
	}
}

func TestEmptyWaitingConsumerOwnsInbox(t *testing.T) {
	g := startGarden(t, nil)
	proxy := newFaultProxy(t, g)
	c := remoteClient(t, proxy.socket, g.cfg.Namespace)
	a := registered(t, c, "a")
	begin := proxy.arm(t, "begin_consume", true)
	begin.pass = true
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		opts := readOptions()
		opts.Wait = true
		_, err := a.Consume(ctx, opts, func(context.Context, []messaging.Message) error { return errors.New("empty handler ran") })
		done <- err
	}()
	await(t, begin.reached)
	begin.once.Do(func() { close(begin.release) })
	if err := c.Unregister(t.Context(), a.ID()); !errors.Is(err, messaging.ErrBusy) {
		t.Fatalf("waiting consumer did not own inbox: %v", err)
	}
	if _, err := a.Consume(t.Context(), readOptions(), func(context.Context, []messaging.Message) error { return nil }); !errors.Is(err, messaging.ErrBusy) {
		t.Fatalf("second empty consumer: %v", err)
	}
	abort := proxy.arm(t, "abort_consume", true)
	abort.pass = true
	cancel()
	await(t, abort.reached)
	assertConsumeAwaitingCleanup(t, done)
	abort.once.Do(func() { close(abort.release) })
	if err := doneError(t, done); !errors.Is(err, context.Canceled) {
		t.Fatalf("waiting cancellation: %v", err)
	}
	_ = pending(t, a)
	if err := c.Unregister(t.Context(), a.ID()); err != nil {
		t.Fatalf("empty consumer cleanup leaked: %v", err)
	}
}

func TestCloseWhileRegistrationReplyIsHeld(t *testing.T) {
	g := startGarden(t, nil)
	proxy := newFaultProxy(t, g)
	c := remoteClient(t, proxy.socket, g.cfg.Namespace)
	registration := proxy.arm(t, "register", true)
	registration.pass = true
	result := make(chan error, 1)
	go func() {
		a, err := c.Register(t.Context(), "late")
		if err == nil {
			select {
			case _, ok := <-a.Notifications():
				if ok {
					err = errors.New("registration returned a live notification after close")
				}
			default:
				err = errors.New("registration returned an open notification after close")
			}
		}
		result <- err
	}()
	await(t, registration.reached)
	closed := make(chan error, 1)
	go func() { closed <- c.Close(t.Context()) }()
	if err := doneError(t, result); !errors.Is(err, messaging.ErrClosed) {
		t.Fatalf("held registration survived close: %v", err)
	}
	registration.once.Do(func() { close(registration.release) })
	if err := doneError(t, closed); err != nil {
		t.Fatalf("close did not join held registration: %v", err)
	}
}

func TestServiceRestartReconcilesLostPublish(t *testing.T) {
	g := startGarden(t, nil)
	process := crashableService(t, g)
	proxy := newFaultProxy(t, g)
	c := remoteClient(t, proxy.socket, g.cfg.Namespace)
	a := registered(t, c, "a")
	publication := proxy.arm(t, "publish", true)
	type outcome struct {
		receipt messaging.Receipt
		err     error
	}
	result := make(chan outcome, 1)
	go func() {
		r, err := a.Publish(t.Context(), a.Inbox(), messaging.Outgoing{Body: "durable outcome"})
		result <- outcome{r, err}
	}()
	await(t, publication.reached)
	if publication.result.Code != "" || publication.result.Receipt.MessageID == "" {
		t.Fatalf("publish did not commit: %+v", publication.result)
	}
	if err := process.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := process.Wait(); err == nil {
		t.Fatal("helper was not killed")
	}
	g.start(t)
	publication.once.Do(func() { close(publication.release) })
	select {
	case r := <-result:
		if r.err != nil || r.receipt != publication.result.Receipt {
			t.Fatalf("restarted mutation changed outcome: %+v %v", r.receipt, r.err)
		}
		if ms := pending(t, a); len(ms) != 1 || ms[0].ID != r.receipt.MessageID {
			t.Fatalf("restarted publication duplicated: %+v", ms)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("publish reconciliation timed out")
	}
}

func TestCanceledPublicationHookKeepsSequenceUsable(t *testing.T) {
	entered := make(chan struct{})
	outcomes := make(chan messaging.PublishResultContext, 3)
	g := startGarden(t, func(c *garden.Config) {
		c.Messaging.Callbacks.AfterPublish = func(c messaging.PublishResultContext) { outcomes <- c }
		c.Messaging.Callbacks.PreparePublish = func(pc messaging.PublishContext) (messaging.Outgoing, error) {
			if pc.Outgoing.Body == "cancel before commit" {
				close(entered)
				<-pc.Done()
				return messaging.Outgoing{}, pc.Err()
			}
			return pc.Outgoing, nil
		}
	})
	c := g.client(t)
	a := registered(t, c, "a")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := a.Publish(ctx, a.Inbox(), messaging.Outgoing{Body: "cancel before commit"})
		done <- err
	}()
	await(t, entered)
	cancel()
	if err := doneError(t, done); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled hook: %v", err)
	}
	r := published(t, a, a.Inbox(), "next operation", messaging.Normal)
	select {
	case got := <-outcomes:
		if !errors.Is(got.Err, context.Canceled) || !strings.Contains(got.Err.Error(), "prepare publish callback") || got.Receipt != (messaging.Receipt{}) {
			t.Fatalf("canceled publication outcome: %+v", got)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("missing canceled publication outcome")
	}
	select {
	case got := <-outcomes:
		if got.Err != nil || got.Receipt != r {
			t.Fatalf("next publication outcome: %+v", got)
		}
	default:
		t.Fatal("missing next publication outcome")
	}
	if len(outcomes) != 0 {
		t.Fatal("reconciliation replayed publication observer")
	}

	if ms := pending(t, a); len(ms) != 1 || ms[0].ID != r.MessageID || ms[0].Body != "next operation" {
		t.Fatalf("canceled mutation admitted or broke sequence: %+v", ms)
	}
}

func TestLargeHandlerErrorRetainsDelivery(t *testing.T) {
	g := startGarden(t, nil)
	c := g.client(t)
	a := registered(t, c, "a")
	receipt := published(t, a, a.Inbox(), "retain after large error", messaging.Normal)
	failure := errors.New(strings.Repeat("failure", 100000))
	n, err := a.Consume(t.Context(), readOptions(), func(context.Context, []messaging.Message) error { return failure })
	if n != 0 || !errors.Is(err, failure) {
		t.Fatalf("handler error lost identity: n=%d err=%v", n, err)
	}
	if ms := pending(t, a); len(ms) != 1 || ms[0].ID != receipt.MessageID {
		t.Fatalf("large diagnostic lost delivery: %+v", ms)
	}
	if n, err := a.Consume(t.Context(), readOptions(), func(context.Context, []messaging.Message) error { return nil }); err != nil || n != 1 {
		t.Fatalf("large error poisoned client: %d %v", n, err)
	}
}

func TestUnresolvedPublishReportsUnknownOutcome(t *testing.T) {
	g := startGarden(t, nil)
	proxy := newFaultProxy(t, g)
	c, err := remote.New(t.Context(), remote.Config{SocketPath: proxy.socket, Namespace: g.cfg.Namespace, RecoveryTimeout: 500 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = c.Close(ctx)
	})
	sender := registered(t, c, "sender")
	receiver := registered(t, g.client(t), "receiver")
	fault := proxy.arm(t, "publish", true)
	done := make(chan error, 1)
	go func() {
		_, err := sender.Publish(t.Context(), receiver.Inbox(), messaging.Outgoing{Body: "uncertain but retained"})
		done <- err
	}()
	await(t, fault.reached)
	if fault.result.Code != "" || fault.result.Receipt.MessageID == "" {
		t.Fatalf("publication was not submitted: %+v", fault.result)
	}
	proxy.blockOperations.Store(true)
	fault.once.Do(func() { close(fault.release) })
	err = doneError(t, done)
	var unknown *remote.OutcomeUnknownError
	if !errors.As(err, &unknown) || !errors.Is(err, messaging.ErrClosed) || unknown.Operation != "publish" || unknown.Sequence == 0 {
		t.Fatalf("unresolved publication lacked typed outcome: %T %v", err, err)
	}
	if ms := pending(t, receiver); len(ms) != 1 || ms[0].ID != fault.result.Receipt.MessageID {
		t.Fatalf("unknown outcome retried as another publication: %+v", ms)
	}
}

// assertConsumeAwaitingCleanup checks that a held cleanup response keeps the
// operation incomplete, rather than hiding asynchronous work behind its return.
func assertConsumeAwaitingCleanup(t *testing.T, done <-chan error) {
	t.Helper()
	timer := time.NewTimer(200 * time.Millisecond)
	defer timer.Stop()
	select {
	case err := <-done:
		t.Fatalf("consume returned before reservation cleanup completed: %v", err)
	case <-timer.C:
	case <-t.Context().Done():
		t.Fatal("test canceled while awaiting joined cleanup")
	}
}
