package broker_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/code/broker"
	"github.com/tfukaza/zenloop/code/brokerclient"
	wire "github.com/tfukaza/zenloop/code/internal/brokerwire"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/messaging/messagingtest"
	"github.com/tfukaza/zenloop/sdk/wordid"
)

func TestRemoteMessagingContract(t *testing.T) {
	messagingtest.Run(t, func(t *testing.T, cfg messaging.Config) messagingtest.Backend {
		g := startBroker(t, func(c *broker.Config) { c.Messaging = cfg })
		return messagingtest.Backend{Broker: g.client(t), Connect: func() messaging.Broker { return g.client(t) }}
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
	if _, err := denied.Send(t.Context(), receiver.ID(), messaging.Outgoing{}); !errors.Is(err, messaging.ErrDenied) {
		t.Fatalf("policy: %v", err)
	}
	if _, err := lead.Send(t.Context(), receiver.ID(), messaging.Outgoing{Body: "large"}); !errors.Is(err, messaging.ErrTooLarge) {
		t.Fatalf("transformed limit: %v", err)
	}
	if ms := pending(t, receiver); len(ms) != 0 {
		t.Fatal("rejected publication changed queue")
	}
	sent(t, lead, receiver.ID(), "raw", messaging.Urgent)
	if ms := pending(t, receiver); len(ms) != 1 || ms[0].From != "lead" || ms[0].Body != "changed" || ms[0].Urgency != messaging.Normal {
		t.Fatalf("hook forged identity: %+v", ms)
	}
	done := make(chan error, 1)
	go func() {
		_, err := lead.Send(t.Context(), receiver.ID(), messaging.Outgoing{Body: "held"})
		done <- err
	}()
	await(t, entered)
	if err := receiverClient.Unregister(t.Context(), receiver.ID()); err != nil {
		t.Fatal(err)
	}
	fresh := registered(t, receiverClient, "receiver")
	open()
	if err := doneError(t, done); !errors.Is(err, messaging.ErrUnregistered) {
		t.Fatalf("replaced recipient: %v", err)
	}
	if ms := pending(t, fresh); len(ms) != 0 {
		t.Fatal("old publication reached replacement")
	}
}

func TestEmptyNonWaitingConsumeDoesNotReserveInbox(t *testing.T) {
	for _, urgentOnly := range []bool{false, true} {
		t.Run(map[bool]string{false: "empty", true: "normal-message-excluded"}[urgentOnly], func(t *testing.T) {
			g := startBroker(t, nil)
			a := newRawAgent(t, g, "receiver")
			sender := registered(t, g.client(t), "sender")
			if urgentOnly {
				sent(t, sender, a.id, "normal", messaging.Normal)
			}
			request := credentials(g, a.opened, a.sequence+1, "begin_consume")
			request.AgentID, request.Inbox, request.Token = []byte(a.id), a.inbox, "empty"
			request.Read = readOptions()
			request.Read.UrgentOnly = urgentOnly
			first := rawCall(t, g.cfg.SocketPath, wire.OperationPath, request)
			a.sequence++
			if first.Code != "" || len(first.Messages) != 0 {
				t.Fatalf("empty consume: %+v", first)
			}
			if !urgentOnly {
				sent(t, sender, a.id, "normal", messaging.Normal)
			}
			if replay := rawCall(t, g.cfg.SocketPath, wire.OperationPath, request); !reflect.DeepEqual(replay, first) {
				t.Fatalf("empty replay changed after publication: %+v / %+v", replay, first)
			}
			next := a.call(t, "begin_consume", func(q *wire.Request) { q.Token, q.Read = "next", readOptions() })
			if next.Code != "" || len(next.Messages) != 1 || string(next.Messages[0].Body) != "normal" {
				t.Fatalf("empty consume reserved inbox or lost message: %+v", next)
			}
			if r := a.call(t, "commit_consume", func(q *wire.Request) { q.Token = "next" }); r.Code != "" || r.Count != 1 {
				t.Fatalf("commit: %+v", r)
			}
			if r := a.call(t, "begin_consume", func(q *wire.Request) { q.Token, q.Read = "empty-again", readOptions() }); r.Code != "" || len(r.Messages) != 0 {
				t.Fatalf("empty again: %+v", r)
			}
			if r := a.call(t, "unregister", nil); r.Code != "" {
				t.Fatalf("empty consume prevented unregister: %+v", r)
			}
		})
	}
}

func TestLostEmptyConsumeReplyDoesNotReserveInbox(t *testing.T) {
	g := startBroker(t, nil)
	proxy := newFaultProxy(t, g)
	c := remoteClient(t, proxy.socket, g.cfg.Namespace)
	a := registered(t, c, "receiver")
	fault := proxy.arm(t, "begin_consume", false)
	n, err := a.Consume(t.Context(), readOptions(), func(context.Context, []messaging.Message) error { return errors.New("empty handler ran") })
	if n != 0 || err != nil {
		t.Fatalf("empty recovery: %d %v", n, err)
	}
	await(t, fault.reached)
	sender := registered(t, g.client(t), "sender")
	sent(t, sender, a.ID(), "later", messaging.Normal)
	if n, err := a.Consume(t.Context(), readOptions(), func(_ context.Context, messages []messaging.Message) error {
		if len(messages) != 1 || messages[0].Body != "later" {
			return errors.New("later publication lost")
		}
		return nil
	}); n != 1 || err != nil {
		t.Fatalf("later consume: %d %v", n, err)
	}
	if err := c.Unregister(t.Context(), a.ID()); err != nil {
		t.Fatal(err)
	}
}

func TestIdentityReservationsReplayAndRestart(t *testing.T) {
	g := startBroker(t, nil)
	opened := rawOpen(t, g)
	request := credentials(g, opened, 1, "reserve_ids")
	request.ReserveCount = wordid.BatchSize
	first := rawCall(t, g.cfg.SocketPath, wire.OperationPath, request)
	if first.Code != "" || len(first.IDs) != wordid.BatchSize {
		t.Fatalf("reserve: %+v", first)
	}
	if replay := rawCall(t, g.cfg.SocketPath, wire.OperationPath, request); !reflect.DeepEqual(first, replay) {
		t.Fatalf("replay changed reservation: %+v", replay)
	}
	client := privateValkey(t, g)
	key := "zlc-broker:{" + g.cfg.Namespace + "}:wordids"
	counters, err := client.Do(t.Context(), client.B().Hgetall().Key(key).Build()).AsStrMap()
	client.Close()
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, id := range first.IDs {
		if !wordid.Valid(id) || seen[id] {
			t.Fatal("invalid ID", id)
		}
		seen[id] = true
		i := strings.LastIndexByte(id, '-')
		issued, _ := strconv.ParseUint(id[i+1:], 10, 64)
		stored, _ := strconv.ParseUint(counters[id[:i]], 10, 64)
		if stored < issued {
			t.Fatalf("unpersisted allocation %q, counters=%v", id, counters)
		}
	}
	g.stop(t)
	g.start(t)
	if replay := rawCall(t, g.cfg.SocketPath, wire.OperationPath, request); !reflect.DeepEqual(first, replay) {
		t.Fatalf("restart replay changed reservation: %+v", replay)
	}
	client = privateValkey(t, g)
	restored, err := client.Do(t.Context(), client.B().Hgetall().Key(key).Build()).AsStrMap()
	client.Close()
	if err != nil || !reflect.DeepEqual(counters, restored) {
		t.Fatalf("counter recovery: %v %v", restored, err)
	}
	c := g.client(t)
	next, err := c.ReserveIDs(t.Context(), wordid.BatchSize)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range next {
		if !wordid.Valid(id) || seen[id] {
			t.Fatal("reused reserved identity", id)
		}
		seen[id] = true
	}
	for _, n := range []int{0, wordid.BatchSize + 1} {
		if _, err := c.ReserveIDs(t.Context(), n); !errors.Is(err, messaging.ErrInvalidArgument) {
			t.Fatalf("invalid count %d: %v", n, err)
		}
	}
}
func TestIdentityReservationsAcrossClientsAndLostReply(t *testing.T) {
	g := startBroker(t, nil)
	proxy := newFaultProxy(t, g)
	first := remoteClient(t, proxy.socket, g.cfg.Namespace)
	fault := proxy.arm(t, "reserve_ids", false)
	ids, err := first.ReserveIDs(t.Context(), wordid.BatchSize)
	if err != nil {
		t.Fatal(err)
	}
	await(t, fault.reached)
	if !reflect.DeepEqual(ids, fault.result.IDs) {
		t.Fatal("lost-reply recovery changed reservation")
	}
	seen := map[string]bool{}
	for _, id := range ids {
		seen[id] = true
	}
	clients := []messaging.Broker{first, g.client(t), g.client(t), g.client(t)}
	var wg sync.WaitGroup
	batches := make(chan []string, len(clients))
	for _, c := range clients {
		wg.Go(func() {
			ids, err := c.ReserveIDs(t.Context(), wordid.BatchSize)
			if err != nil {
				t.Error(err)
				return
			}
			batches <- ids
		})
	}
	wg.Wait()
	close(batches)
	for ids := range batches {
		for _, id := range ids {
			if !wordid.Valid(id) || seen[id] {
				t.Fatal("duplicate across clients", id)
			}
			seen[id] = true
		}
	}
	if len(seen) != (len(clients)+1)*wordid.BatchSize {
		t.Fatal("missing IDs", len(seen))
	}
}
func TestBrokerReadableMessagingIdentities(t *testing.T) {
	g := startBroker(t, nil)
	b := g.client(t)
	ids, err := b.ReserveIDs(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	agentID := "worker-" + ids[0]
	a := registered(t, b, agentID)
	channel := channelCreate(t, a, "team", messaging.ChannelOptions{})
	receipt := sent(t, a, a.ID(), "hello", messaging.Normal)
	for prefix, id := range map[string]string{"inbox": string(a.Inbox()), "channel": string(channel), "message": string(receipt.MessageID)} {
		if !strings.HasPrefix(id, prefix+"-") || !wordid.Valid(strings.TrimPrefix(id, prefix+"-")) {
			t.Fatalf("%s: %q", prefix, id)
		}
	}
	messages := pending(t, a)
	if len(messages) != 1 || messages[0].From != agentID || messages[0].ID != receipt.MessageID {
		t.Fatalf("messages %+v", messages)
	}
}

func TestIdentityReservationPersistenceFailure(t *testing.T) {
	g := startBroker(t, nil)
	broker := g.client(t)
	client := privateValkey(t, g)
	key := "zlc-broker:{" + g.cfg.Namespace + "}:wordids"
	if err := client.Do(t.Context(), client.B().Set().Key(key).Value("wrong type").Build()).Error(); err != nil {
		client.Close()
		t.Fatal(err)
	}
	client.Close()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	ids, err := broker.ReserveIDs(ctx, wordid.BatchSize)
	if err == nil || len(ids) != 0 {
		t.Fatalf("failed persistence issued IDs: %v %v", ids, err)
	}
	await(t, g.server.Done())
	g.stop(t)
	stop := startRawValkey(t, g)
	defer stop()
	client = privateValkey(t, g)
	defer client.Close()
	persisted, err := client.Do(t.Context(), client.B().Hgetall().Key("zlc-broker:{"+g.cfg.Namespace+"}:clients").Build()).AsStrMap()
	if err != nil {
		t.Fatal(err)
	}
	if len(persisted) == 0 {
		t.Fatal("missing persisted client")
	}
	for _, raw := range persisted {
		var record struct {
			Sequence uint64
			Result   wire.Response
		}
		if err := json.Unmarshal([]byte(raw), &record); err != nil {
			t.Fatal(err)
		}
		if record.Sequence != 0 || len(record.Result.IDs) != 0 {
			t.Fatal("failed reservation became a replayable success")
		}
	}
}

// BenchmarkIdentityAllocation includes server allocations in this process and
// counter-map warmup. Reservation results are discarded; no queues retain history.
func BenchmarkIdentityAllocation(b *testing.B) {
	binary := os.Getenv("ZENLOOP_TEST_VALKEY_BINARY")
	if binary == "" {
		b.Skip("set ZENLOOP_TEST_VALKEY_BINARY for real-Valkey allocation benchmarks")
	}
	if !filepath.IsAbs(binary) {
		b.Fatal("Valkey binary must be absolute")
	}
	for _, kind := range []string{"reserve-batch32", "amortized-cached"} {
		b.Run(kind, func(b *testing.B) {
			base, err := os.MkdirTemp("", "zb-id-bench-")
			if err != nil {
				b.Fatal(err)
			}
			b.Cleanup(func() { _ = os.RemoveAll(base) })
			ctx, cancel := context.WithTimeout(b.Context(), 2*time.Minute)
			b.Cleanup(cancel)
			cfg := broker.Config{SocketPath: filepath.Join(base, "broker.sock"), DataDir: filepath.Join(base, "data"), ValkeyBinary: binary, Namespace: "bench", Messaging: queueConfig(), MaxClients: 2, MaxPendingChannelOperations: 4, HeartbeatInterval: 200 * time.Millisecond, LeaseDuration: 10 * time.Second}
			server, err := broker.Start(ctx, cfg)
			if err != nil {
				b.Fatal(err)
			}
			b.Cleanup(func() {
				cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
				defer stop()
				if err := server.Close(cleanup); err != nil {
					b.Error(err)
				}
			})
			client, err := brokerclient.New(ctx, brokerclient.Config{SocketPath: cfg.SocketPath, Namespace: cfg.Namespace})
			if err != nil {
				b.Fatal(err)
			}
			b.Cleanup(func() {
				cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
				defer stop()
				if err := client.Close(cleanup); err != nil {
					b.Error(err)
				}
			})
			reservations := 0
			allocator := wordid.NewAllocator(func(ctx context.Context, n int) ([]string, error) { reservations++; return client.ReserveIDs(ctx, n) })
			b.ReportAllocs()
			for b.Loop() {
				if kind == "reserve-batch32" {
					if _, err := client.ReserveIDs(ctx, wordid.BatchSize); err != nil {
						b.Fatal(err)
					}
				} else {
					if _, err := allocator.Next(ctx, "tool"); err != nil {
						b.Fatal(err)
					}
				}
			}
			if kind == "amortized-cached" && reservations != (b.N+wordid.BatchSize-1)/wordid.BatchSize {
				b.Fatalf("%d calls made %d reservations", b.N, reservations)
			}
		})
	}
}

// One sparse publication must not make unrelated registrations perform durable
// empty reads. The control request joins the notification reader's client mutex.
func TestRemotePublicationTargetsOneOf32Registrations(t *testing.T) {
	g := startBroker(t, func(cfg *broker.Config) { cfg.Messaging.Limits.MaxAgents = 32 })
	proxy := newFaultProxy(t, g)
	client := remoteClient(t, proxy.socket, g.cfg.Namespace)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	agents := make([]messaging.Agent, 32)
	for i := range agents {
		agents[i] = registered(t, client, fmt.Sprintf("recipient-%d", i))
		awaitArrival(t, ctx, agents[i].Notifications())
	}
	before := proxy.controlCalls.Load()
	receipt := sent(t, agents[0], agents[0].ID(), "sparse publication", messaging.Normal)
	awaitArrival(t, ctx, agents[0].Notifications())
	if _, err := client.Channels(ctx); err != nil {
		t.Fatal(err)
	}
	checks := 0
	for i, agent := range agents {
		if i != 0 {
			select {
			case <-agent.Notifications():
			default:
				continue
			}
		}
		checks++
		n, err := agent.Consume(ctx, readOptions(), func(_ context.Context, messages []messaging.Message) error {
			if i != 0 || len(messages) != 1 || messages[0].ID != receipt.MessageID || messages[0].Body != "sparse publication" {
				return fmt.Errorf("unexpected recipient %d batch: %+v", i, messages)
			}
			return nil
		})
		want := 0
		if i == 0 {
			want = 1
		}
		if err != nil || n != want {
			t.Fatalf("recipient %d consumed %d: %v", i, n, err)
		}
	}
	operations := proxy.controlCalls.Load() - before
	t.Logf("one publication among 32 registrations: %d notified checks, %d HTTP operations (including one synchronization listing)", checks, operations)
	if checks != 1 || operations != 4 {
		t.Fatalf("unrelated registrations performed work: checks=%d operations=%d; want 1 and 4", checks, operations)
	}
}

func TestRemoteChannelLifecycleTargetsAffectedMembers(t *testing.T) {
	g := startBroker(t, nil)
	client := g.client(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	owner := registered(t, client, "owner")
	member := registered(t, client, "member")
	unrelated := registered(t, client, "unrelated")
	for _, agent := range []messaging.Agent{owner, member, unrelated} {
		awaitArrival(t, ctx, agent.Notifications())
	}
	queue := channelCreate(t, owner, "team", messaging.ChannelOptions{})
	channelSubscribe(t, member, "team", messaging.ChannelOptions{})
	broadcast(t, owner, queue, "pending", 1)
	awaitArrival(t, ctx, member.Notifications())
	quiet := func(agents ...messaging.Agent) {
		t.Helper()
		if _, err := client.Channels(ctx); err != nil {
			t.Fatal(err)
		}
		for _, agent := range agents {
			select {
			case <-agent.Notifications():
				t.Fatalf("unrelated registration %s was notified", agent.ID())
			default:
			}
		}
	}
	quiet(owner, unrelated)
	if err := owner.DeleteChannel(ctx, queue, messaging.DeleteChannelOptions{}); !errors.Is(err, messaging.ErrNotEmpty) {
		t.Fatalf("unread deletion: %v", err)
	}
	awaitArrival(t, ctx, owner.Notifications())
	awaitArrival(t, ctx, member.Notifications())
	quiet(unrelated)
	if err := member.Unsubscribe(ctx, queue); err != nil {
		t.Fatal(err)
	}
	awaitArrival(t, ctx, member.Notifications())
	quiet(owner, unrelated)
	if err := owner.DeleteChannel(ctx, queue, messaging.DeleteChannelOptions{}); err != nil {
		t.Fatal(err)
	}
	awaitArrival(t, ctx, owner.Notifications())
	quiet(member, unrelated)
}

func notificationStream(t *testing.T, ctx context.Context, g *brokerFixture, credentials wire.Response) *json.Decoder {
	t.Helper()
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", g.cfg.SocketPath)
	}}
	t.Cleanup(transport.CloseIdleConnections)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://broker/v1/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Zenloop-Protocol", "1")
	req.Header.Set("X-Zenloop-Client", credentials.Client)
	req.Header.Set("X-Zenloop-Namespace", g.cfg.Namespace)
	req.Header.Set("Authorization", "Bearer "+credentials.Secret)
	response, err := (&http.Client{Transport: transport}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = response.Body.Close() })
	decoder := json.NewDecoder(response.Body)
	var ready wire.Notification
	if err := decoder.Decode(&ready); err != nil || !ready.Ready {
		t.Fatalf("stream readiness: %+v %v", ready, err)
	}
	return decoder
}

func TestRemoteNotificationStreamsIndependentlyObserveTargetedArrivals(t *testing.T) {
	g := startBroker(t, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	opened := rawOpen(t, g)
	inboxes := make([]messaging.QueueID, 2)
	for i := range inboxes {
		req := credentials(g, opened, uint64(i+1), "register")
		req.AgentID = []byte(fmt.Sprintf("raw-recipient-%d", i))
		result := rawCall(t, g.cfg.SocketPath, wire.OperationPath, req)
		if result.Code != "" || result.Inbox == "" {
			t.Fatalf("register: %+v", result)
		}
		inboxes[i] = result.Inbox
	}
	first := notificationStream(t, ctx, g, opened)
	second := notificationStream(t, ctx, g, opened)
	sender := registered(t, g.client(t), "producer")
	for _, index := range []int{0, 1, 0} {
		sent(t, sender, fmt.Sprintf("raw-recipient-%d", index), "coalesced", messaging.Normal)
	}
	for i, stream := range []*json.Decoder{first, second} {
		seen := make(map[messaging.QueueID]bool)
		for len(seen) != 2 {
			var event wire.Notification
			if err := stream.Decode(&event); err != nil {
				t.Fatalf("stream %d lost arrivals: %v", i, err)
			}
			if event.Ready || event.Lifecycle || event.Code != "" || event.Inbox != inboxes[0] && event.Inbox != inboxes[1] {
				t.Fatalf("stream %d got untargeted or unexpected event: %+v", i, event)
			}
			seen[event.Inbox] = true
		}
	}
	// A newly established stream always announces Ready; the remote client uses
	// this to recheck every live registration, including earlier queued arrivals.
	_ = notificationStream(t, ctx, g, opened)
}

func TestPublicationDuringRegistrationResponseIsObserved(t *testing.T) {
	g := startBroker(t, nil)
	proxy := newFaultProxy(t, g)
	client := remoteClient(t, proxy.socket, g.cfg.Namespace)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	fault := proxy.arm(t, "register", true)
	fault.pass = true
	type registration struct {
		agent messaging.Agent
		err   error
	}
	done := make(chan registration, 1)
	go func() { a, err := client.Register(ctx, "joining"); done <- registration{a, err} }()
	await(t, fault.reached)
	sender := registered(t, g.client(t), "producer")
	receipt := sent(t, sender, "joining", "before registration response", messaging.Normal)
	fault.once.Do(func() { close(fault.release) })
	var receiver messaging.Agent
	select {
	case result := <-done:
		if result.err != nil {
			t.Fatal(result.err)
		}
		receiver = result.agent
	case <-ctx.Done():
		t.Fatal("registration did not finish")
	}
	awaitArrival(t, ctx, receiver.Notifications())
	n, err := receiver.Consume(ctx, readOptions(), func(_ context.Context, messages []messaging.Message) error {
		if len(messages) != 1 || messages[0].ID != receipt.MessageID || messages[0].Body != "before registration response" {
			return fmt.Errorf("lost registration-racing publication: %+v", messages)
		}
		return nil
	})
	if err != nil || n != 1 {
		t.Fatalf("consume: %d %v", n, err)
	}
}

func TestPublishCallbackLifecycle(t *testing.T) {
	failure := errors.New("publication hook failed")
	for _, name := range []string{"success", "prepare_error", "invalid_candidate", "large_candidate", "before_error", "full", "after_only", "after_only_full", "invalid_input", "unknown_queue", "denied"} {
		t.Run(name, func(t *testing.T) {
			var mu sync.Mutex
			var order []string
			var outcome messaging.PublishResultContext
			record := func(stage string) { mu.Lock(); defer mu.Unlock(); order = append(order, stage) }
			cfg := queueConfig()
			cfg.Limits.MaxMessageBytes = 32
			cfg.Limits.MaxInboxMessages = 1
			cfg.Callbacks.Authorize = func(c messaging.OperationContext) error {
				if c.Operation != messaging.PublishOperation {
					return messaging.DefaultAuthorize(c)
				}
				record("authorize")
				if name == "denied" {
					return messaging.ErrDenied
				}
				return messaging.DefaultAuthorize(c)
			}
			cfg.Callbacks.PreparePublish = func(c messaging.PublishContext) (messaging.Outgoing, error) {
				record("prepare")
				if c.Channel == nil || c.Channel.Name != "team" {
					t.Errorf("prepare snapshot: %+v", c.Channel)
				}
				if c.Channel != nil {
					c.Channel.Name = "mutated"
				}
				switch name {
				case "prepare_error":
					return messaging.Outgoing{Body: "failed candidate", Urgency: messaging.Normal}, failure
				case "invalid_candidate":
					return messaging.Outgoing{Urgency: 99}, nil
				case "large_candidate":
					return messaging.Outgoing{Body: strings.Repeat("x", 33)}, nil
				}
				return messaging.Outgoing{Body: "prepared"}, nil
			}
			cfg.Callbacks.BeforePublish = func(c messaging.PublishContext) error {
				record("before")
				if c.Outgoing.Body != "prepared" || c.Outgoing.Urgency != messaging.Normal || c.Channel == nil || c.Channel.Name != "team" {
					t.Errorf("before candidate: %+v", c)
				}
				if c.Channel != nil {
					c.Channel.Name = "mutated again"
				}
				if name == "before_error" {
					return failure
				}
				return nil
			}
			cfg.Callbacks.AfterPublish = func(c messaging.PublishResultContext) {
				mu.Lock()
				defer mu.Unlock()
				order = append(order, "after")
				outcome = c
			}
			afterOnly := strings.HasPrefix(name, "after_only")
			if afterOnly {
				cfg.Callbacks.PreparePublish = nil
				cfg.Callbacks.BeforePublish = nil
			}
			g := startBroker(t, func(c *broker.Config) { c.Messaging = cfg })
			ctx := t.Context()
			a := registered(t, g.client(t), "a")
			yes := true
			queue, err := a.CreateChannel(ctx, "team", messaging.ChannelOptions{Echo: &yes})
			if err != nil {
				t.Fatal(err)
			}
			full := name == "full" || name == "after_only_full"
			if full {
				if _, err := a.Publish(ctx, queue, messaging.Outgoing{Body: "seed"}); err != nil {
					t.Fatal(err)
				}
				mu.Lock()
				order = nil
				outcome = messaging.PublishResultContext{}
				mu.Unlock()
			}
			input := messaging.Outgoing{Body: "input"}
			if name == "invalid_input" {
				input.Urgency = 99
			}
			if name == "unknown_queue" {
				queue = "missing"
			}
			receipt, err := a.Publish(ctx, queue, input)
			mu.Lock()
			gotOrder := append([]string(nil), order...)
			got := outcome
			mu.Unlock()
			wantOrder := []string{"authorize", "prepare", "before", "after"}
			wantErr := error(nil)
			wantBody := "prepared"
			switch name {
			case "prepare_error":
				wantOrder = []string{"authorize", "prepare", "after"}
				wantErr = failure
				wantBody = "failed candidate"
			case "invalid_candidate":
				wantOrder = []string{"authorize", "prepare", "after"}
				wantErr = messaging.ErrInvalidArgument
				wantBody = ""
			case "large_candidate":
				wantOrder = []string{"authorize", "prepare", "after"}
				wantErr = messaging.ErrTooLarge
				wantBody = strings.Repeat("x", 33)
			case "before_error":
				wantErr = failure
			case "full", "after_only_full":
				wantErr = messaging.ErrFull
			case "invalid_input":
				wantOrder = nil
				wantErr = messaging.ErrInvalidArgument
			case "unknown_queue":
				wantOrder = nil
				wantErr = messaging.ErrUnknownChannel
			case "denied":
				wantOrder = []string{"authorize"}
				wantErr = messaging.ErrDenied
			}
			if afterOnly {
				wantOrder = []string{"authorize", "after"}
				wantBody = "input"
			}
			if !reflect.DeepEqual(gotOrder, wantOrder) {
				t.Fatalf("callback order: got %v want %v", gotOrder, wantOrder)
			}
			if (err == nil) != (wantErr == nil) {
				t.Fatalf("publish error: got %v want %v", err, wantErr)
			}
			// Custom server errors keep their identity in server callbacks, not across IPC.
			if wantErr != failure && !errors.Is(err, wantErr) {
				t.Fatalf("publish error identity: %v", err)
			}
			stage := map[string]string{"denied": "authorize callback", "prepare_error": "prepare publish callback", "before_error": "before publish callback"}[name]
			if stage != "" && (err == nil || !strings.Contains(err.Error(), stage)) {
				t.Fatalf("callback error lacks stage %q: %v", stage, err)
			}
			admitted := name != "invalid_input" && name != "unknown_queue" && name != "denied"
			if admitted {
				if stage != "" && (got.Err == nil || !strings.Contains(got.Err.Error(), stage)) {
					t.Fatalf("callback outcome lacks stage %q: %v", stage, got.Err)
				}
				if !errors.Is(got.Err, wantErr) || got.Receipt != receipt || got.Outgoing.Body != wantBody || got.Channel == nil || got.Channel.Name != "team" || got.Queue != queue || got.AgentID != "a" {
					t.Fatalf("publication outcome: %+v, receipt %+v, want error %v", got, receipt, wantErr)
				}
				if wantErr != nil && got.Receipt != (messaging.Receipt{}) {
					t.Fatal("failed publication has receipt")
				}
				if wantErr == nil && (receipt.MessageID == "" || got.Outgoing.Urgency != messaging.Normal) {
					t.Fatalf("missing committed outcome: %+v", got)
				}
			}
			messages, peekErr := a.Peek(ctx, messaging.ReadOptions{MaxMessages: 8, MaxBytes: 1024})
			wantCount := 0
			if full || wantErr == nil {
				wantCount = 1
			}
			if peekErr != nil || len(messages) != wantCount {
				t.Fatalf("queue: %+v %v", messages, peekErr)
			}
			if wantErr == nil && (messages[0].Body != wantBody || messages[0].Urgency != got.Outgoing.Urgency) {
				t.Fatalf("queued candidate differs from outcome: %+v %+v", messages, got)
			}
		})
	}
}

func TestServiceShutdownJoinsAfterPublish(t *testing.T) {
	entered, canceled := make(chan struct{}), make(chan struct{})
	release, open := unblock(t)
	defer open()
	g := startBroker(t, func(c *broker.Config) {
		c.Messaging.Callbacks.AfterPublish = func(c messaging.PublishResultContext) {
			if c.Err != nil || c.Receipt.MessageID == "" {
				t.Errorf("after commit: %+v", c)
			}
			close(entered)
			<-c.Done()
			close(canceled)
			<-release
		}
	})
	a := registered(t, g.client(t), "publisher")
	published := make(chan error, 1)
	go func() {
		_, err := a.Send(t.Context(), a.ID(), messaging.Outgoing{Body: "committed"})
		published <- err
	}()
	await(t, entered)
	closed := make(chan error, 1)
	go func() { closed <- g.server.Close(t.Context()) }()
	await(t, canceled)
	select {
	case err := <-closed:
		t.Fatalf("shutdown escaped observer: %v", err)
	default:
	}
	open()
	if err := doneError(t, closed); err != nil {
		t.Fatal(err)
	}
	_ = doneError(t, published)
}
