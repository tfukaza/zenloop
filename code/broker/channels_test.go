package broker_test

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/code/broker"
	"github.com/tfukaza/zenloop/code/brokerclient"
	wire "github.com/tfukaza/zenloop/code/internal/brokerwire"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/valkey-io/valkey-go"
)

func channelCreate(t *testing.T, a messaging.Agent, name string, opts messaging.ChannelOptions) messaging.QueueID {
	t.Helper()
	id, err := a.CreateChannel(t.Context(), name, opts)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func channelSubscribe(t *testing.T, a messaging.Agent, name string, opts messaging.ChannelOptions) messaging.QueueID {
	t.Helper()
	id, err := a.Subscribe(t.Context(), name, opts)
	if err != nil || id == "" {
		t.Fatalf("subscribe %q: %q %v", name, id, err)
	}
	return id
}
func queueInfo(t *testing.T, b messaging.Broker, id messaging.QueueID) messaging.ChannelInfo {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	qs, err := b.Channels(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range qs {
		if q.ID == id {
			return q
		}
	}
	t.Fatalf("missing channel %s in %+v", id, qs)
	return messaging.ChannelInfo{}
}
func channelBodies(t *testing.T, a messaging.Agent, want ...string) []messaging.Message {
	t.Helper()
	ms := pending(t, a)
	got := make([]string, 0, len(ms))
	for _, m := range ms {
		got = append(got, m.Body)
	}
	if !reflect.DeepEqual(got, append([]string{}, want...)) {
		t.Fatalf("%s pending %q, want %q", a.ID(), got, want)
	}
	return ms
}
func broadcast(t *testing.T, a messaging.Agent, id messaging.QueueID, body string, count int) messaging.Receipt {
	t.Helper()
	r, err := a.Publish(t.Context(), id, messaging.Outgoing{Body: body})
	if err != nil || r.MessageID == "" || r.Queue != id || r.Recipients != count {
		t.Fatalf("broadcast: %+v %v, expected %d recipients", r, err, count)
	}
	return r
}

func TestChannelConcurrentCreateAndCommitMembership(t *testing.T) {
	t.Run("single-creator", func(t *testing.T) {
		var creates atomic.Int32
		g := startBroker(t, func(c *broker.Config) {
			c.MaxClients = 32
			c.Messaging.Callbacks.OnEvent = func(ec messaging.EventContext) {
				if ec.Event.Kind == messaging.ChannelCreated {
					creates.Add(1)
				}
			}
		})
		clients := make([]messaging.Broker, 16)
		agents := make([]messaging.Agent, 16)
		for i := range agents {
			clients[i] = g.client(t)
			agents[i] = registered(t, clients[i], fmt.Sprint("a", i))
		}
		type outcome struct {
			id  messaging.QueueID
			err error
		}
		results := make(chan outcome, len(agents))
		start := make(chan struct{})
		for _, a := range agents {
			go func() {
				<-start
				id, err := a.CreateChannel(t.Context(), "team", messaging.ChannelOptions{})
				results <- outcome{id, err}
			}()
		}
		close(start)
		var id messaging.QueueID
		var conflicts int
		for range agents {
			select {
			case r := <-results:
				switch {
				case r.err == nil && r.id != "" && id == "":
					id = r.id
				case errors.Is(r.err, messaging.ErrConflict) && r.id == "":
					conflicts++
				default:
					t.Fatalf("unexpected concurrent create: %+v", r)
				}
			case <-time.After(8 * time.Second):
				t.Fatal("concurrent creation stuck")
			}
		}
		if id == "" || conflicts != len(agents)-1 {
			t.Fatalf("creation id %q, conflicts %d", id, conflicts)
		}
		if q := queueInfo(t, clients[0], id); q.Subscribers != 1 || creates.Load() != 1 {
			t.Fatalf("concurrent create %+v events=%d", q, creates.Load())
		}
		for _, a := range agents {
			if joined := channelSubscribe(t, a, "team", messaging.ChannelOptions{}); joined != id {
				t.Fatalf("joined %q, want %q", joined, id)
			}
		}
		if q := queueInfo(t, clients[0], id); q.Subscribers != len(agents) {
			t.Fatalf("explicit joins: %+v", q)
		}
	})
	t.Run("membership-after-hook", func(t *testing.T) {
		entered := make(chan struct{})
		release, open := unblock(t)
		var once sync.Once
		g := startBroker(t, func(c *broker.Config) {
			c.Messaging.Callbacks.PreparePublish = func(pc messaging.PublishContext) (messaging.Outgoing, error) {
				once.Do(func() { close(entered) })
				select {
				case <-release:
				case <-pc.Done():
					return messaging.Outgoing{}, pc.Err()
				}
				return messaging.Outgoing{Body: "transformed", Urgency: messaging.Urgent}, nil
			}
		})
		lead := registered(t, g.client(t), "lead")
		old := registered(t, g.client(t), "old")
		fresh := registered(t, g.client(t), "fresh")
		id := channelCreate(t, old, "team", messaging.ChannelOptions{})
		result := make(chan error, 1)
		go func() {
			r, err := lead.Publish(t.Context(), id, messaging.Outgoing{Body: "raw"})
			if err == nil && r.Recipients != 1 {
				err = fmt.Errorf("recipient count %d", r.Recipients)
			}
			result <- err
		}()
		await(t, entered)
		if err := old.Unsubscribe(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		channelSubscribe(t, fresh, "team", messaging.ChannelOptions{})
		open()
		if err := doneError(t, result); err != nil {
			t.Fatal(err)
		}
		channelBodies(t, old)
		ms := channelBodies(t, fresh, "transformed")
		if ms[0].Urgency != messaging.Urgent {
			t.Fatal("transformed urgency lost")
		}
	})
}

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
	id := channelCreate(t, owner, "team", messaging.ChannelOptions{})
	channelSubscribe(t, worker, "team", messaging.ChannelOptions{})
	broadcast(t, lead, id, "save", 2)
	saved, release := holdChannelSave(t, worker, readOptions(), nil)
	ownerSaved, releaseOwner := holdChannelSave(t, owner, readOptions(), nil)
	begin := proxy.arm(t, "begin_delete", true)
	begin.pass = true
	result := make(chan error, 1)
	go func() { result <- owner.DeleteChannel(t.Context(), id, messaging.DeleteChannelOptions{Discard: true}) }()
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
	closing, observe := channelEvents(messaging.ChannelClosing)
	reopened, observeReopen := channelEvents(messaging.ChannelReopened)
	g := startBroker(t, func(c *broker.Config) {
		c.MaxPendingChannelOperations = 1
		c.Messaging.Callbacks.OnEvent = func(ec messaging.EventContext) { observe(ec); observeReopen(ec) }
	})
	c := g.client(t)
	owner := registered(t, c, "owner")
	saving := registered(t, c, "saving")
	secondSaving := registered(t, c, "second-saving")
	first := channelCreate(t, owner, "first", messaging.ChannelOptions{})
	second := channelCreate(t, owner, "second", messaging.ChannelOptions{})
	channelSubscribe(t, saving, "first", messaging.ChannelOptions{})
	channelSubscribe(t, secondSaving, "second", messaging.ChannelOptions{})
	broadcast(t, owner, first, "held", 1)
	broadcast(t, owner, second, "second-held", 1)
	saved, release := holdChannelSave(t, saving, readOptions(), nil)
	secondSaved, releaseSecond := holdChannelSave(t, secondSaving, readOptions(), nil)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	deleted := make(chan error, 1)
	go func() { deleted <- owner.DeleteChannel(ctx, first, messaging.DeleteChannelOptions{Discard: true}) }()
	await(t, closing)
	if err := owner.DeleteChannel(t.Context(), second, messaging.DeleteChannelOptions{}); !errors.Is(err, messaging.ErrFull) {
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
	go func() { secondDeleted <- owner.DeleteChannel(t.Context(), second, messaging.DeleteChannelOptions{}) }()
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
			id := channelCreate(t, owner, "team", messaging.ChannelOptions{})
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
			go func() { deleted <- owner.DeleteChannel(t.Context(), id, messaging.DeleteChannelOptions{Discard: true}) }()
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

func TestCanceledUnsubscribePreservesMembershipAndUnread(t *testing.T) {
	g := startBroker(t, nil)
	proxy := newFaultProxy(t, g)
	c := remoteClient(t, proxy.socket, g.cfg.Namespace)
	a := registered(t, c, "a")
	lead := registered(t, c, "lead")
	id := channelCreate(t, a, "team", messaging.ChannelOptions{})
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

func TestChannelConfigBoundsBeforeStartup(t *testing.T) {
	base := t.TempDir()
	cfg := broker.Config{SocketPath: filepath.Join(base, "broker.sock"), DataDir: filepath.Join(base, "data"), Namespace: "test", ValkeyBinary: filepath.Join(base, "not-used"), MaxClients: 2, MaxPendingChannelOperations: 64, Messaging: queueConfig()}
	for _, kind := range []string{"pending-zero", "pending-negative", "discovery-frame", "discovery-overflow"} {
		t.Run(kind, func(t *testing.T) {
			candidate := cfg
			switch kind {
			case "pending-zero":
				candidate.MaxPendingChannelOperations = 0
			case "pending-negative":
				candidate.MaxPendingChannelOperations = -1
			case "discovery-frame":
				candidate.Messaging.Limits.MaxChannels = 1 << 20
			case "discovery-overflow":
				candidate.Messaging.Limits.MaxChannels = int(^uint(0) >> 1)
			}
			if s, err := broker.Start(t.Context(), candidate); !errors.Is(err, messaging.ErrInvalidArgument) {
				if s != nil {
					_ = s.Close(t.Context())
				}
				t.Fatalf("invalid bound admitted: %v", err)
			}
		})
	}
}

func TestProtocolVersionRejectedBeforeClientAdmission(t *testing.T) {
	g := startBroker(t, func(c *broker.Config) { c.MaxClients = 1 })
	for _, version := range []int{0, 4} {
		r := rawCall(t, g.cfg.SocketPath, "/v1/open", wire.Request{Protocol: version, Namespace: g.cfg.Namespace})
		if !errors.Is(r.Error(), messaging.ErrUnsupported) || r.Client != "" {
			t.Fatalf("protocol %d admitted: %+v", version, r)
		}
	}
	r := rawCall(t, g.cfg.SocketPath, "/v1/open", wire.Request{Protocol: 1, Namespace: g.cfg.Namespace})
	if r.Error() != nil || r.Protocol != 1 || r.Client == "" || r.Secret == "" {
		t.Fatalf("handshake version %+v", r)
	}
}

func TestIncompatibleStoreRejectedWithoutClearing(t *testing.T) {
	g := startBroker(t, nil)
	c := privateValkey(t, g)
	current, err := c.Do(t.Context(), c.B().Get().Key("zlc-broker:contract").Build()).ToString()
	if err != nil {
		t.Fatal(err)
	}
	incompatibleContract := strings.Replace(current, `"Version":1,`, `"Version":4,`, 1)
	if incompatibleContract == current {
		t.Fatalf("store contract does not record v1: %s", current)
	}
	if err := c.Do(t.Context(), c.B().Set().Key("zlc-broker:contract").Value(incompatibleContract).Build()).Error(); err != nil {
		t.Fatal(err)
	}
	incompatibleStream := "zlc-broker:{" + g.cfg.Namespace + "}:q:test-inbox:1"
	storedBody := base64.StdEncoding.EncodeToString([]byte("unread durable message"))
	if err := c.Do(t.Context(), c.B().Xadd().Key(incompatibleStream).Id("*").FieldValue().FieldValue("id", "test-message").FieldValue("from", base64.StdEncoding.EncodeToString([]byte("test-owner"))).FieldValue("body", storedBody).Build()).Error(); err != nil {
		t.Fatal(err)
	}
	c.Close()
	g.stop(t)
	if s, err := broker.Start(t.Context(), g.cfg); err == nil {
		_ = s.Close(t.Context())
		t.Fatal("incompatible store silently reset")
	} else if !strings.Contains(err.Error(), "incompatible zlc-broker store or configuration") {
		t.Fatalf("unexpected startup failure: %v", err)
	}
	stop := startRawValkey(t, g)
	defer stop()
	c = privateValkey(t, g)
	defer c.Close()
	for key, want := range map[string]string{"zlc-broker:contract": incompatibleContract} {
		got, err := c.Do(t.Context(), c.B().Get().Key(key).Build()).ToString()
		if err != nil || got != want {
			t.Fatalf("incompatible data altered %s=%q %v", key, got, err)
		}
	}
	entries, err := c.Do(t.Context(), c.B().Xrange().Key(incompatibleStream).Start("-").End("+").Build()).AsXRange()
	if err != nil || len(entries) != 1 || entries[0].FieldValues["id"] != "test-message" || entries[0].FieldValues["body"] != storedBody {
		t.Fatalf("queued message altered %+v %v", entries, err)
	}
}

func TestUnrecognizedStoreRejectedWithoutInitializing(t *testing.T) {
	g := startBroker(t, nil)
	c := privateValkey(t, g)
	const contract = "zlc-broker:contract"
	const foreign = "zg:contract"
	if err := c.Do(t.Context(), c.B().Del().Key(contract).Build()).Error(); err != nil {
		t.Fatal(err)
	}
	if err := c.Do(t.Context(), c.B().Set().Key(foreign).Value("foreign data").Build()).Error(); err != nil {
		t.Fatal(err)
	}
	c.Close()
	g.stop(t)
	if s, err := broker.Start(t.Context(), g.cfg); err == nil {
		_ = s.Close(t.Context())
		t.Fatal("unrecognized store silently initialized")
	} else if !strings.Contains(err.Error(), "unrecognized zlc-broker store") {
		t.Fatalf("unexpected startup failure: %v", err)
	}
	stop := startRawValkey(t, g)
	defer stop()
	c = privateValkey(t, g)
	defer c.Close()
	if err := c.Do(t.Context(), c.B().Get().Key(contract).Build()).Error(); !valkey.IsValkeyNil(err) {
		t.Fatalf("new store contract lookup: %v", err)
	}
	got, err := c.Do(t.Context(), c.B().Get().Key(foreign).Build()).ToString()
	if err != nil || got != "foreign data" {
		t.Fatalf("foreign data = %q, %v", got, err)
	}
}

func startRawValkey(t *testing.T, g *brokerFixture) func() {
	t.Helper()
	socket := filepath.Join(g.cfg.DataDir, "v.sock")
	cmd := exec.Command(g.cfg.ValkeyBinary, "--port", "0", "--unixsocket", socket, "--unixsocketperm", "600", "--dir", g.cfg.DataDir, "--save", "", "--appendonly", "yes", "--appendfsync", "always", "--daemonize", "no")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	joined := make(chan struct{})
	go func() { _ = cmd.Wait(); close(joined) }()
	stop := func() { _ = cmd.Process.Kill(); <-joined }
	t.Cleanup(stop)
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	retry := time.NewTicker(10 * time.Millisecond)
	defer retry.Stop()
	for {
		conn, err := net.DialTimeout("unix", socket, 50*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return stop
		}
		select {
		case <-retry.C:
		case <-deadline.C:
			t.Fatal("standalone Valkey startup timeout")
			return stop
		case <-joined:
			t.Fatal("standalone Valkey exited")
			return stop
		case <-t.Context().Done():
			t.Fatal(t.Context().Err())
			return stop
		}
	}
}
