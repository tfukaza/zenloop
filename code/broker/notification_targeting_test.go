package broker_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/code/broker"
	wire "github.com/tfukaza/zenloop/internal/brokerwire"
	"github.com/tfukaza/zenloop/sdk/messaging"
)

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
	receipt := published(t, agents[0], agents[0].Inbox(), "sparse publication", messaging.Normal)
	awaitArrival(t, ctx, agents[0].Notifications())
	if _, err := client.Queues(ctx); err != nil {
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
	queue := channelSubscribe(t, owner, "team", messaging.ChannelOptions{})
	channelSubscribe(t, member, "team", messaging.ChannelOptions{})
	broadcast(t, owner, queue, "pending", 1)
	awaitArrival(t, ctx, member.Notifications())
	quiet := func(agents ...messaging.Agent) {
		t.Helper()
		if _, err := client.Queues(ctx); err != nil {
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
	if err := owner.DeleteQueue(ctx, queue, messaging.DeleteOptions{}); !errors.Is(err, messaging.ErrNotEmpty) {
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
	if err := owner.DeleteQueue(ctx, queue, messaging.DeleteOptions{}); err != nil {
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
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://broker"+wire.EventsPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Zenloop-Protocol", strconv.Itoa(wire.ProtocolVersion))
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
	for _, inbox := range []messaging.QueueID{inboxes[0], inboxes[1], inboxes[0]} {
		published(t, sender, inbox, "coalesced", messaging.Normal)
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
	receipt := published(t, sender, fault.result.Inbox, "before registration response", messaging.Normal)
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
