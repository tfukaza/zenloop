package broker_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/code/broker"
	wire "github.com/tfukaza/zenloop/internal/brokerwire"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/model"
)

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
	subscribeFault := proxy.arm(t, "subscribe", false)
	id := channelSubscribe(t, owner, "team", messaging.ChannelOptions{})
	await(t, subscribeFault.reached)
	if id != subscribeFault.result.Queue || queueInfo(t, c, id).Subscribers != 1 {
		t.Fatal("subscribe replay created another ID/member")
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
	id := channelSubscribe(t, owner, "team", messaging.ChannelOptions{})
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
	if err := ownerClient.DeleteQueue(t.Context(), id, messaging.DeleteOptions{Discard: true}); err != nil {
		t.Fatal(err)
	}
	if n := payloadCount(t, g); n != 1 {
		t.Fatalf("unacknowledged read lost payload: %d", n)
	}
	newID := channelSubscribe(t, owner, "team", messaging.ChannelOptions{})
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
	if _, err := readerClient.Queues(t.Context()); err != nil {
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
	id := channelSubscribe(t, owner, "team", messaging.ChannelOptions{})
	channelSubscribe(t, other, "team", messaging.ChannelOptions{})
	published(t, lead, owner.Inbox(), "direct", messaging.Normal)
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
	if err := c.DeleteQueue(t.Context(), id, messaging.DeleteOptions{Discard: true}); err != nil {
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

func TestLifecycleTokensAndTransientFence(t *testing.T) {
	for _, outcome := range []string{"reopened", "deleted"} {
		t.Run(outcome, func(t *testing.T) {
			g := startBroker(t, nil)
			a := newRawAgent(t, g, "a")
			foreign := newRawAgent(t, g, "foreign")
			r := a.call(t, "subscribe", func(q *wire.Request) { q.Name = "team"; yes := true; q.Options = &messaging.ChannelOptions{Echo: &yes} })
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
				q.Delete = &messaging.DeleteOptions{Discard: true}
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
			if r = a.call(t, "finish_channel", func(q *wire.Request) { q.Token = "leave"; q.Queue = id }); !errors.Is(r.Error(), messaging.ErrQueueClosing) {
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
	id := channelSubscribe(t, owner, "team", messaging.ChannelOptions{})
	abandoned := newRawAgent(t, g, "abandoned")
	if r := abandoned.call(t, "subscribe", func(q *wire.Request) { q.Name = "team" }); r.Code != "" {
		t.Fatal(r.Code)
	}
	broadcast(t, owner, id, "orphan read", 1)
	if r := abandoned.call(t, "peek", func(q *wire.Request) { q.Read = readOptions() }); r.Code != "" || len(r.Messages) != 1 {
		t.Fatalf("peek %+v", r)
	}
	if err := admin.DeleteQueue(t.Context(), id, messaging.DeleteOptions{Discard: true}); err != nil {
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
	if _, err := admin.Queues(t.Context()); err != nil {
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
		id = channelSubscribe(t, a, "team", messaging.ChannelOptions{})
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
	if err := host.DeleteQueue(t.Context(), id, messaging.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	for i, s := range sessions {
		if err := s.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
		if counts[i].Load() != 1 || len(s.Tasks()) != 1 || s.History().Len() != 2 || !strings.Contains(s.History().At(0).Text(), "exact team payload") {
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
	id := channelSubscribe(t, owner, "team", messaging.ChannelOptions{})
	if r := reader.call(t, "subscribe", func(q *wire.Request) { q.Name = "team" }); r.Code != "" {
		t.Fatal(r.Code)
	}
	broadcast(t, owner, id, "old", 1)
	if r := reader.call(t, "peek", func(q *wire.Request) { q.Read = readOptions() }); r.Code != "" || len(r.Messages) != 1 {
		t.Fatalf("pinned read %+v", r)
	}
	if err := host.DeleteQueue(t.Context(), id, messaging.DeleteOptions{Discard: true}); err != nil {
		t.Fatal(err)
	}
	published(t, owner, owner.Inbox(), "new", messaging.Normal)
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
	created := owner.call(t, "subscribe", func(q *wire.Request) { q.Name = "team" })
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
		q.Delete = &messaging.DeleteOptions{Discard: true}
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
	if err := live.DeleteQueue(t.Context(), id, messaging.DeleteOptions{}); err != nil {
		t.Fatal("host could not delete orphan", err)
	}
}
