package broker_test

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

	"github.com/tfukaza/zenloop/code/broker"
	"github.com/tfukaza/zenloop/code/brokerclient"
	wire "github.com/tfukaza/zenloop/code/internal/brokerwire"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/model"
)

func TestLostMutationReplies(t *testing.T) {
	var afterCalls atomic.Int32
	g := startBroker(t, func(c *broker.Config) {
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
	receipt := sent(t, a, a.ID(), "once", messaging.Normal)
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
			g := startBroker(t, nil)
			proxy := newFaultProxy(t, g)
			c := remoteClient(t, proxy.socket, g.cfg.Namespace)
			a := registered(t, c, "a")
			var first, fault *responseFault
			if kind == "read_consume" {
				first = proxy.arm(t, "begin_consume", true)
				first.pass = true
			} else {
				sent(t, a, a.ID(), "retained", messaging.Normal)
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
				sent(t, sender, a.ID(), "retained", messaging.Normal)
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
	g := startBroker(t, nil)
	opened := rawOpen(t, g)
	req := credentials(g, opened, 1, "register")
	req.AgentID = []byte("a")
	first := rawCall(t, g.cfg.SocketPath, wire.OperationPath, req)
	if first.Code != "" || first.Inbox == "" {
		t.Fatalf("register: %+v", first)
	}
	duplicate := rawCall(t, g.cfg.SocketPath, wire.OperationPath, req)
	if !reflect.DeepEqual(first, duplicate) {
		t.Fatalf("replayed outcome: %+v / %+v", first, duplicate)
	}
	changed := req
	changed.AgentID = []byte("altered")
	if result := rawCall(t, g.cfg.SocketPath, wire.OperationPath, changed); result.Code == "" {
		t.Fatal("changed replay accepted")
	}
	other := rawOpen(t, g)
	foreign := credentials(g, other, 1, "publish")
	foreign.AgentID = []byte("a")
	foreign.Inbox = first.Inbox
	foreign.RecipientID = []byte("a")
	foreign.Outgoing = wire.Outgoing{Body: []byte("forged")}
	if r := rawCall(t, g.cfg.SocketPath, wire.OperationPath, foreign); r.Code == "" {
		t.Fatal("foreign session impersonated registration")
	}
	alternate := registered(t, g.client(t), "alternate")
	req = credentials(g, opened, 2, "publish")
	req.AgentID = []byte("a")
	req.Inbox = first.Inbox
	req.RecipientID = []byte("a")
	req.Outgoing = wire.Outgoing{Body: []byte("only once")}
	publication := rawCall(t, g.cfg.SocketPath, wire.OperationPath, req)
	if publication.Code != "" || publication.Receipt.MessageID == "" {
		t.Fatalf("publication: %+v", publication)
	}
	if again := rawCall(t, g.cfg.SocketPath, wire.OperationPath, req); !reflect.DeepEqual(again, publication) {
		t.Fatalf("publication replay: %+v", again)
	}
	changed = req
	changed.RecipientID = []byte(alternate.ID())
	if result := rawCall(t, g.cfg.SocketPath, wire.OperationPath, changed); result.Code != wire.Stale {
		t.Fatalf("replay with changed recipient: %+v", result)
	}
	if ms := pending(t, alternate); len(ms) != 0 {
		t.Fatalf("replay reached an alternate recipient: %+v", ms)
	}
	old := credentials(g, opened, 1, "register")
	old.AgentID = []byte("a")
	if r := rawCall(t, g.cfg.SocketPath, wire.OperationPath, old); r.Code == "" {
		t.Fatal("retired sequence executed again")
	}
	req = credentials(g, opened, 3, "peek")
	req.AgentID = []byte("a")
	req.Inbox = first.Inbox
	req.Read = readOptions()
	if r := rawCall(t, g.cfg.SocketPath, wire.OperationPath, req); r.Code != "" || len(r.Messages) != 1 || r.Messages[0].ID != publication.Receipt.MessageID {
		t.Fatalf("replay duplicated queue: %+v", r)
	}
	req = credentials(g, opened, wire.MaxSequence+1, "register")
	req.AgentID = []byte("overflow")
	if r := rawCall(t, g.cfg.SocketPath, wire.OperationPath, req); r.Code == "" {
		t.Fatal("imprecise overflowing sequence accepted")
	}
}

func TestRawResolveOnlyDoesNotPublish(t *testing.T) {
	g := startBroker(t, nil)
	opened := rawOpen(t, g)
	req := credentials(g, opened, 1, "register")
	req.AgentID = []byte("a")
	registered := rawCall(t, g.cfg.SocketPath, wire.OperationPath, req)
	if registered.Code != "" {
		t.Fatal(registered.Code)
	}
	req = credentials(g, opened, 2, "publish")
	req.AgentID = []byte("a")
	req.Inbox = registered.Inbox
	req.RecipientID = []byte("a")
	req.Outgoing.Body = []byte("must never arrive")
	req.ResolveOnly = true
	canceled := rawCall(t, g.cfg.SocketPath, wire.OperationPath, req)
	if !errors.Is(canceled.Error(), context.Canceled) {
		t.Fatalf("unapplied cancellation: %+v", canceled)
	}
	req.ResolveOnly = false
	if again := rawCall(t, g.cfg.SocketPath, wire.OperationPath, req); !reflect.DeepEqual(again, canceled) {
		t.Fatalf("canceled operation executed: %+v", again)
	}
	req = credentials(g, opened, 3, "peek")
	req.AgentID = []byte("a")
	req.Inbox = registered.Inbox
	req.Read = readOptions()
	if r := rawCall(t, g.cfg.SocketPath, wire.OperationPath, req); r.Code != "" || len(r.Messages) != 0 {
		t.Fatalf("canceled publish retained: %+v", r)
	}
}

func TestServiceProcessCrashResumesActiveSave(t *testing.T) {
	g := startBroker(t, nil)
	process := crashableService(t, g)
	c := g.client(t)
	a := registered(t, c, "a")
	r := sent(t, a, a.ID(), "durable", messaging.Normal)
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
	sent(t, a, a.ID(), "still registered", messaging.Normal)
}

func TestValkeyCrashRestoresAcknowledgedPublication(t *testing.T) {
	g := startBroker(t, nil)
	c := g.client(t)
	a := registered(t, c, "a")
	r := sent(t, a, a.ID(), "persist before reply", messaging.Normal)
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
	g := startBroker(t, nil)
	leadClient := g.client(t)
	workerClient := g.client(t)
	lead := registered(t, leadClient, "lead")
	worker := registered(t, workerClient, "worker")
	r := sent(t, lead, worker.ID(), "survives publisher", messaging.Unspecified)
	if err := leadClient.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if ms := pending(t, worker); len(ms) != 1 || ms[0].ID != r.MessageID {
		t.Fatalf("client close affected recipient: %+v", ms)
	}
	if _, err := lead.Send(t.Context(), worker.ID(), messaging.Outgoing{}); !errors.Is(err, messaging.ErrClosed) {
		t.Fatalf("closed client: %v", err)
	}
	id := channelCreate(t, worker, "team", messaging.ChannelOptions{})
	if qs, err := worker.Channels(t.Context()); err != nil || len(qs) != 1 || qs[0].ID != id {
		t.Fatalf("channel discovery after other client closed: %+v %v", qs, err)
	}
	if err := worker.DeleteChannel(t.Context(), id, messaging.DeleteChannelOptions{}); err != nil {
		t.Fatalf("channel deletion after other client closed: %v", err)
	}
}

func TestEmptyWaitingConsumerOwnsInbox(t *testing.T) {
	g := startBroker(t, nil)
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
	g := startBroker(t, nil)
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
	g := startBroker(t, nil)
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
		r, err := a.Send(t.Context(), a.ID(), messaging.Outgoing{Body: "durable outcome"})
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
	g := startBroker(t, func(c *broker.Config) {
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
		_, err := a.Send(ctx, a.ID(), messaging.Outgoing{Body: "cancel before commit"})
		done <- err
	}()
	await(t, entered)
	cancel()
	if err := doneError(t, done); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled hook: %v", err)
	}
	r := sent(t, a, a.ID(), "next operation", messaging.Normal)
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
	g := startBroker(t, nil)
	c := g.client(t)
	a := registered(t, c, "a")
	receipt := sent(t, a, a.ID(), "retain after large error", messaging.Normal)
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
	g := startBroker(t, nil)
	proxy := newFaultProxy(t, g)
	c, err := brokerclient.New(t.Context(), brokerclient.Config{SocketPath: proxy.socket, Namespace: g.cfg.Namespace, RecoveryTimeout: 500 * time.Millisecond})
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
		_, err := sender.Send(t.Context(), receiver.ID(), messaging.Outgoing{Body: "uncertain but retained"})
		done <- err
	}()
	await(t, fault.reached)
	if fault.result.Code != "" || fault.result.Receipt.MessageID == "" {
		t.Fatalf("publication was not submitted: %+v", fault.result)
	}
	proxy.blockOperations.Store(true)
	fault.once.Do(func() { close(fault.release) })
	err = doneError(t, done)
	var unknown *brokerclient.OutcomeUnknownError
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

func payloadCount(t *testing.T, g *brokerFixture) int64 {
	t.Helper()
	c := privateValkey(t, g)
	defer c.Close()
	n, err := c.Do(t.Context(), c.B().Hlen().Key("zlc-broker:{"+g.cfg.Namespace+"}:bodies").Build()).AsInt64()
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestChannelLostRepliesPreserveIdentityAndFanout(t *testing.T) {
	g := startBroker(t, nil)
	proxy := newFaultProxy(t, g)
	c := remoteClient(t, proxy.socket, g.cfg.Namespace)
	owner := registered(t, c, "owner")
	otherClient := g.client(t)
	other := registered(t, otherClient, "other")
	late := registered(t, otherClient, "late")
	createFault := proxy.arm(t, "create_channel", false)
	id := channelCreate(t, owner, "team", messaging.ChannelOptions{})
	await(t, createFault.reached)
	if id != createFault.result.Queue || queueInfo(t, c, id).Subscribers != 1 {
		t.Fatal("create replay changed the channel ID or membership")
	}
	channelSubscribe(t, other, "team", messaging.ChannelOptions{})
	publishFault := proxy.arm(t, "publish", true)
	type publishResult struct {
		receipt messaging.Receipt
		err     error
	}
	done := make(chan publishResult, 1)
	go func() {
		r, err := owner.Publish(t.Context(), id, messaging.Outgoing{Body: "one"})
		done <- publishResult{r, err}
	}()
	await(t, publishFault.reached)
	channelSubscribe(t, late, "team", messaging.ChannelOptions{})
	publishFault.once.Do(func() { close(publishFault.release) })
	select {
	case result := <-done:
		if result.err != nil || result.receipt.MessageID != publishFault.result.Receipt.MessageID || result.receipt.Recipients != 1 {
			t.Fatalf("changed publication receipt %+v %v", result.receipt, result.err)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("publication replay blocked")
	}
	channelBodies(t, owner)
	channelBodies(t, other, "one")
	channelBodies(t, late)
	if n := payloadCount(t, g); n != 1 {
		t.Fatalf("shared publication payload count %d", n)
	}
}

func TestReadReplayPinsOutliveChannelDeletion(t *testing.T) {
	g := startBroker(t, nil)
	ownerClient := g.client(t)
	owner := registered(t, ownerClient, "owner")
	proxy := newFaultProxy(t, g)
	readerClient := remoteClient(t, proxy.socket, g.cfg.Namespace)
	reader := registered(t, readerClient, "reader")
	id := channelCreate(t, owner, "team", messaging.ChannelOptions{})
	channelSubscribe(t, reader, "team", messaging.ChannelOptions{})
	sent := broadcast(t, owner, id, string([]byte{0xff, 0, 'p'}), 1)
	fault := proxy.arm(t, "peek", true)
	type result struct {
		messages []messaging.Message
		err      error
	}
	done := make(chan result, 1)
	go func() { ms, err := reader.Peek(t.Context(), readOptions()); done <- result{ms, err} }()
	await(t, fault.reached)
	if fault.result.Code != "" || len(fault.result.Messages) != 1 {
		t.Fatalf("read not persisted %+v", fault.result)
	}
	if err := ownerClient.DeleteChannel(t.Context(), id, messaging.DeleteChannelOptions{Discard: true}); err != nil {
		t.Fatal(err)
	}
	if n := payloadCount(t, g); n != 1 {
		t.Fatalf("unacknowledged read lost payload: %d", n)
	}
	newID := channelCreate(t, owner, "team", messaging.ChannelOptions{})
	if newID == id {
		t.Fatal("queue ID reused")
	}
	fault.once.Do(func() { close(fault.release) })
	select {
	case r := <-done:
		if r.err != nil || len(r.messages) != 1 || r.messages[0].ID != sent.MessageID || r.messages[0].Queue != id || r.messages[0].Body != string([]byte{0xff, 0, 'p'}) {
			t.Fatalf("replayed read %+v %v", r.messages, r.err)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("read replay blocked")
	}
	if _, err := readerClient.Channels(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := payloadCount(t, g); n != 0 {
		t.Fatalf("acknowledged read retained payload: %d", n)
	}
	if q := queueInfo(t, ownerClient, newID); q.Closing || q.Subscribers != 1 {
		t.Fatal("late replay affected recreated channel")
	}
}

func TestReplacingReadPinsAndMixedBatches(t *testing.T) {
	g := startBroker(t, nil)
	c := g.client(t)
	lead := registered(t, c, "lead")
	owner := registered(t, c, "owner")
	other := registered(t, g.client(t), "other")
	id := channelCreate(t, owner, "team", messaging.ChannelOptions{})
	channelSubscribe(t, other, "team", messaging.ChannelOptions{})
	sent(t, lead, owner.ID(), "direct", messaging.Normal)
	sent := broadcast(t, lead, id, "shared", 2)
	for range 4 {
		ms := channelBodies(t, owner, "direct", "shared")
		if ms[1].ID != sent.MessageID || ms[1].Queue != id {
			t.Fatal("read replacement changed identity")
		}
		if n := payloadCount(t, g); n != 2 {
			t.Fatalf("repeated read grew/misreleased payloads %d", n)
		}
	}
	if _, err := owner.Consume(t.Context(), readOptions(), func(_ context.Context, ms []messaging.Message) error {
		if len(ms) != 2 || ms[0].Queue != owner.Inbox() || ms[1].Queue != id {
			return errors.New("lost mixed destination")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if n := payloadCount(t, g); n != 1 {
		t.Fatalf("direct payload not released %d", n)
	}
	channelBodies(t, other, "shared")
	if err := c.DeleteChannel(t.Context(), id, messaging.DeleteChannelOptions{Discard: true}); err != nil {
		t.Fatal(err)
	}
	if n := payloadCount(t, g); n != 1 {
		t.Fatalf("other client's peek pin not retained %d", n)
	}
	if err := otherClientAck(t, other); err != nil {
		t.Fatal(err)
	}
	if n := payloadCount(t, g); n != 0 {
		t.Fatalf("last read pin not released %d", n)
	}
}

// A new empty Peek acknowledges the prior result while preserving the same handle.
func otherClientAck(t *testing.T, a messaging.Agent) error {
	t.Helper()
	ms, err := a.Peek(t.Context(), readOptions())
	if err == nil && len(ms) != 0 {
		return fmt.Errorf("expected empty inbox %+v", ms)
	}
	return err
}

type rawAgent struct {
	g        *brokerFixture
	opened   wire.Response
	sequence uint64
	id       string
	inbox    messaging.QueueID
}

func newRawAgent(t *testing.T, g *brokerFixture, id string) *rawAgent {
	t.Helper()
	a := &rawAgent{g: g, opened: rawOpen(t, g), id: id}
	r := a.call(t, "register", nil)
	if r.Code != "" {
		t.Fatal(r.Code)
	}
	a.inbox = r.Inbox
	return a
}
func (a *rawAgent) call(t *testing.T, kind string, edit func(*wire.Request)) wire.Response {
	t.Helper()
	a.sequence++
	r := credentials(a.g, a.opened, a.sequence, kind)
	r.AgentID = []byte(a.id)
	r.Inbox = a.inbox
	if edit != nil {
		edit(&r)
	}
	return rawCall(t, a.g.cfg.SocketPath, wire.OperationPath, r)
}

func TestCreateReplayAndDuplicate(t *testing.T) {
	g := startBroker(t, nil)
	owner := newRawAgent(t, g, "owner")
	request := credentials(g, owner.opened, owner.sequence+1, "create_channel")
	request.AgentID, request.Inbox, request.Name = []byte(owner.id), owner.inbox, "review"
	first := rawCall(t, g.cfg.SocketPath, wire.OperationPath, request)
	if first.Code != "" || first.Queue == "" {
		t.Fatalf("create: %+v", first)
	}
	g.stop(t)
	g.start(t)
	replay := rawCall(t, g.cfg.SocketPath, wire.OperationPath, request)
	if replay.Code != "" || replay.Queue != first.Queue {
		t.Fatalf("create replay: %+v, want channel %q", replay, first.Queue)
	}
	request.Sequence++
	if duplicate := rawCall(t, g.cfg.SocketPath, wire.OperationPath, request); duplicate.Queue != "" || !errors.Is(duplicate.Error(), messaging.ErrConflict) {
		t.Fatalf("fresh duplicate: %+v", duplicate)
	}
	if q := queueInfo(t, g.client(t), first.Queue); q.OwnerID != owner.id || q.Subscribers != 1 {
		t.Fatalf("channel after replay: %+v", q)
	}
}

func TestLifecycleTokensAndTransientFence(t *testing.T) {
	for _, outcome := range []string{"reopened", "deleted"} {
		t.Run(outcome, func(t *testing.T) {
			g := startBroker(t, nil)
			a := newRawAgent(t, g, "a")
			foreign := newRawAgent(t, g, "foreign")
			r := a.call(t, "create_channel", func(q *wire.Request) { q.Name = "team"; yes := true; q.Options = &messaging.ChannelOptions{Echo: &yes} })
			if r.Code != "" {
				t.Fatal(r.Code)
			}
			id := r.Queue
			if r = a.call(t, "publish", func(q *wire.Request) { q.Queue = id; q.Outgoing.Body = []byte("held") }); r.Code != "" {
				t.Fatal(r.Code)
			}
			if r = a.call(t, "begin_consume", func(q *wire.Request) { q.Token = "save"; q.Read = readOptions() }); r.Code != "" || len(r.Messages) != 1 {
				t.Fatalf("save %+v", r)
			}
			if r = a.call(t, "begin_unsubscribe", func(q *wire.Request) { q.Queue = id; q.Token = "leave" }); r.Code != "" || !r.Pending {
				t.Fatalf("leave %+v", r)
			}
			if r = a.call(t, "begin_unsubscribe", func(q *wire.Request) { q.Queue = id; q.Token = "leave" }); !errors.Is(r.Error(), messaging.ErrConflict) {
				t.Fatalf("duplicate leave token %+v", r)
			}
			if r = a.call(t, "finish_channel", func(q *wire.Request) { q.Queue = id; q.Token = "leave" }); r.Code != "" || !r.Pending {
				t.Fatalf("duplicate begin canceled original intent %+v", r)
			}
			if r = foreign.call(t, "cancel_channel", func(q *wire.Request) { q.Token = "leave"; q.Queue = id }); r.Code == "" {
				t.Fatal("foreign client canceled lifecycle token")
			}
			if r = a.call(t, "begin_delete", func(q *wire.Request) {
				q.Queue = id
				q.Token = "delete"
				q.Delete = &wire.DeleteOptions{Discard: true}
			}); r.Code != "" || !r.Pending {
				t.Fatalf("delete %+v", r)
			}
			if outcome == "reopened" {
				if r = a.call(t, "cancel_channel", func(q *wire.Request) { q.Token = "delete"; q.Queue = id }); r.Code != "" {
					t.Fatal(r.Code)
				}
			} else {
				if r = a.call(t, "abort_consume", func(q *wire.Request) { q.Token = "save" }); r.Code != "" {
					t.Fatal(r.Code)
				}
				if r = a.call(t, "finish_channel", func(q *wire.Request) { q.Token = "delete"; q.Queue = id }); r.Code != "" || r.Pending {
					t.Fatalf("finish delete %+v", r)
				}
			}
			if r = a.call(t, "finish_channel", func(q *wire.Request) { q.Token = "leave"; q.Queue = id }); !errors.Is(r.Error(), messaging.ErrChannelClosing) {
				t.Fatalf("forgot transient fence %+v", r)
			}
			if outcome == "reopened" {
				if r = a.call(t, "abort_consume", func(q *wire.Request) { q.Token = "save" }); r.Code != "" {
					t.Fatal(r.Code)
				}
			}
		})
	}
}

func TestChannelReadResultPinsReleasedByExpiry(t *testing.T) {
	g := startBroker(t, func(c *broker.Config) {
		c.HeartbeatInterval = 100 * time.Millisecond
		c.LeaseDuration = 600 * time.Millisecond
	})
	admin := g.client(t)
	owner := registered(t, admin, "owner")
	id := channelCreate(t, owner, "team", messaging.ChannelOptions{})
	abandoned := newRawAgent(t, g, "abandoned")
	if r := abandoned.call(t, "subscribe", func(q *wire.Request) { q.Name = "team" }); r.Code != "" {
		t.Fatal(r.Code)
	}
	broadcast(t, owner, id, "orphan read", 1)
	if r := abandoned.call(t, "peek", func(q *wire.Request) { q.Read = readOptions() }); r.Code != "" || len(r.Messages) != 1 {
		t.Fatalf("peek %+v", r)
	}
	if err := admin.DeleteChannel(t.Context(), id, messaging.DeleteChannelOptions{Discard: true}); err != nil {
		t.Fatal(err)
	}
	if n := payloadCount(t, g); n != 1 {
		t.Fatal("missing replay pin", n)
	}
	timer := time.NewTimer(2 * g.cfg.LeaseDuration)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
	if n := payloadCount(t, g); n != 0 {
		t.Fatal("expired replay pin leaked", n)
	}
	if _, err := admin.Channels(t.Context()); err != nil {
		t.Fatal("live admin expired", err)
	}
}

type capturingBroker struct {
	messaging.Broker
	registered chan messaging.Agent
}

func (b capturingBroker) Register(ctx context.Context, id string) (messaging.Agent, error) {
	a, err := b.Broker.Register(ctx, id)
	if err == nil {
		b.registered <- a
	}
	return a, err
}

func TestBroadcastReceivesOneCopyPerSDKSession(t *testing.T) {
	g := startBroker(t, nil)
	host := g.client(t)
	broker := capturingBroker{Broker: host, registered: make(chan messaging.Agent, 2)}
	lead := registered(t, host, "lead")
	var sessions []*sdk.Session
	var requests []chan model.Request
	var counts []*atomic.Int32
	var id messaging.QueueID
	for range 2 {
		calls := &atomic.Int32{}
		received := make(chan model.Request, 1)
		s, err := sdk.NewSession(t.Context(), &sdk.Agent{Parameters: agentctx.AgentParameters{Model: deliveryModel{received: received, calls: calls}}}, sdk.SessionConfig{WorkingDir: t.TempDir(), Messaging: broker})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close(context.Background()) })
		a := <-broker.registered
		if id == "" {
			id = channelCreate(t, a, "team", messaging.ChannelOptions{})
		} else {
			channelSubscribe(t, a, "team", messaging.ChannelOptions{})
		}
		sessions = append(sessions, s)
		requests = append(requests, received)
		counts = append(counts, calls)
	}
	sent := broadcast(t, lead, id, "exact team payload", 2)
	for _, received := range requests {
		select {
		case request := <-received:
			if request.Messages().Len() != 1 || request.Messages().At(0).Role() != model.User || strings.Count(request.Messages().At(0).Text(), "exact team payload") != 1 || !strings.Contains(request.Messages().At(0).Text(), string(sent.MessageID)) || !strings.Contains(request.Messages().At(0).Text(), string(id)) {
				t.Fatalf("wrong delivered team conversation: %+v", request.Messages())
			}
		case <-time.After(5 * time.Second):
			t.Fatal("broadcast did not schedule each agent")
		}
	}
	if err := host.DeleteChannel(t.Context(), id, messaging.DeleteChannelOptions{}); err != nil {
		t.Fatal(err)
	}
	for i, s := range sessions {
		if err := s.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
		if counts[i].Load() != 1 || s.Snapshot().Status == sdk.AgentUnassigned || s.History().Len() != 2 || !strings.Contains(s.History().At(0).Text(), "exact team payload") {
			t.Fatal("channel deletion changed delivered history or repeated inference")
		}
	}
}

func TestReplayPinsDoNotChargePendingQuota(t *testing.T) {
	g := startBroker(t, func(c *broker.Config) {
		c.Messaging.Limits.MaxPendingMessages = 1
		c.Messaging.Limits.MaxPendingBytes = 3
	})
	host := g.client(t)
	owner := registered(t, host, "owner")
	reader := newRawAgent(t, g, "reader")
	id := channelCreate(t, owner, "team", messaging.ChannelOptions{})
	if r := reader.call(t, "subscribe", func(q *wire.Request) { q.Name = "team" }); r.Code != "" {
		t.Fatal(r.Code)
	}
	broadcast(t, owner, id, "old", 1)
	if r := reader.call(t, "peek", func(q *wire.Request) { q.Read = readOptions() }); r.Code != "" || len(r.Messages) != 1 {
		t.Fatalf("pinned read %+v", r)
	}
	if err := host.DeleteChannel(t.Context(), id, messaging.DeleteChannelOptions{Discard: true}); err != nil {
		t.Fatal(err)
	}
	sent(t, owner, owner.ID(), "new", messaging.Normal)
	if n := payloadCount(t, g); n != 2 {
		t.Fatalf("expected retained replay and new pending payload, got %d", n)
	}
	if r := reader.call(t, "queues", nil); r.Code != "" {
		t.Fatal(r.Code)
	}
	if n := payloadCount(t, g); n != 1 {
		t.Fatalf("read acknowledgment did not free replay pin: %d", n)
	}
	if _, err := owner.Consume(t.Context(), readOptions(), func(context.Context, []messaging.Message) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if n := payloadCount(t, g); n != 0 {
		t.Fatalf("last payload leaked: %d", n)
	}
}

func TestExpiredOwnerReopensFenceAndPreservesChannel(t *testing.T) {
	g := startBroker(t, func(c *broker.Config) {
		c.HeartbeatInterval = 100 * time.Millisecond
		c.LeaseDuration = 800 * time.Millisecond
	})
	owner := newRawAgent(t, g, "gone")
	created := owner.call(t, "create_channel", func(q *wire.Request) { q.Name = "team" })
	if created.Code != "" {
		t.Fatal(created.Code)
	}
	id := created.Queue
	live := g.client(t)
	reader := registered(t, live, "reader")
	lead := registered(t, live, "lead")
	channelSubscribe(t, reader, "team", messaging.ChannelOptions{})
	sent := broadcast(t, lead, id, "survives owner expiry", 2)
	if r := owner.call(t, "begin_consume", func(q *wire.Request) { q.Token = "save"; q.Read = readOptions() }); r.Code != "" || len(r.Messages) != 1 {
		t.Fatalf("owner save %+v", r)
	}
	if r := owner.call(t, "begin_delete", func(q *wire.Request) {
		q.Queue = id
		q.Token = "delete"
		q.Delete = &wire.DeleteOptions{Discard: true}
	}); r.Code != "" || !r.Pending {
		t.Fatalf("owner deletion %+v", r)
	}
	timer := time.NewTimer(2 * g.cfg.LeaseDuration)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
	q := queueInfo(t, live, id)
	if q.Closing || q.OwnerID != "gone" || q.Subscribers != 1 {
		t.Fatalf("expired owner changed channel %+v", q)
	}
	ms := channelBodies(t, reader, "survives owner expiry")
	if ms[0].ID != sent.MessageID {
		t.Fatal("other delivery identity changed")
	}
	if r := owner.call(t, "finish_channel", func(q *wire.Request) { q.Queue = id; q.Token = "delete" }); r.Code != wire.Expired {
		t.Fatalf("expired lifecycle revived %+v", r)
	}
	if _, err := reader.Consume(t.Context(), readOptions(), func(context.Context, []messaging.Message) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if n := payloadCount(t, g); n != 0 {
		t.Fatalf("expired owner retained payload references %d", n)
	}
	if err := live.DeleteChannel(t.Context(), id, messaging.DeleteChannelOptions{}); err != nil {
		t.Fatal("host could not delete orphan", err)
	}
}
