package broker_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/code/broker"
	"github.com/tfukaza/zenloop/sdk/messaging"
)

func channelSubscribe(t *testing.T, a messaging.Agent, name string, opts messaging.ChannelOptions) messaging.QueueID {
	t.Helper()
	id, err := a.Subscribe(t.Context(), name, opts)
	if err != nil || id == "" {
		t.Fatalf("subscribe %q: %q %v", name, id, err)
	}
	return id
}
func queueInfo(t *testing.T, b messaging.Broker, id messaging.QueueID) messaging.QueueInfo {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	qs, err := b.Queues(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range qs {
		if q.ID == id {
			return q
		}
	}
	t.Fatalf("missing channel %s in %+v", id, qs)
	return messaging.QueueInfo{}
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

func TestChannelContract(t *testing.T) {
	for _, backend := range []string{"embedded", "remote"} {
		t.Run(backend, func(t *testing.T) {
			b := contractBroker(t, backend, queueConfig())
			owner := registered(t, b, "owner")
			worker := registered(t, b, "worker")
			lead := registered(t, b, "lead")
			id := channelSubscribe(t, owner, "team", messaging.ChannelOptions{})
			if channelSubscribe(t, owner, "team", messaging.ChannelOptions{}) != id || channelSubscribe(t, worker, "team", messaging.ChannelOptions{}) != id {
				t.Fatal("idempotent/converging subscribe changed ID")
			}
			q := queueInfo(t, b, id)
			if q.Name != "team" || q.OwnerID != "owner" || q.Subscribers != 2 || q.Urgency != messaging.Normal || q.Echo || q.Closing {
				t.Fatalf("defaults %+v", q)
			}
			q.Name = "mutated"
			q.OwnerID = "worker"
			q.Echo = true
			if q = queueInfo(t, b, id); q.Name != "team" || q.OwnerID != "owner" || q.Echo {
				t.Fatal("mutable snapshot changed channel")
			}
			yes := true
			for _, opts := range []messaging.ChannelOptions{{Urgency: messaging.Urgent}, {Echo: &yes}} {
				if _, err := worker.Subscribe(t.Context(), "team", opts); !errors.Is(err, messaging.ErrConflict) {
					t.Fatal("conflicting subscribe:", err)
				}
			}
			r := broadcast(t, lead, id, string([]byte{0xff, 0, 'x'}), 2)
			for _, a := range []messaging.Agent{owner, worker} {
				ms := channelBodies(t, a, string([]byte{0xff, 0, 'x'}))
				if ms[0].ID != r.MessageID || ms[0].Queue != id || ms[0].From != "lead" || ms[0].Urgency != messaging.Normal {
					t.Fatalf("delivery %+v", ms)
				}
			}
			failure := errors.New("save failed")
			if n, err := owner.Consume(t.Context(), readOptions(), func(_ context.Context, ms []messaging.Message) error { ms[0].Body = "changed"; return failure }); n != 0 || !errors.Is(err, failure) {
				t.Fatalf("failed save %d %v", n, err)
			}
			if n, err := owner.Consume(t.Context(), readOptions(), func(context.Context, []messaging.Message) error { return nil }); n != 1 || err != nil {
				t.Fatalf("consume %d %v", n, err)
			}
			channelBodies(t, owner)
			channelBodies(t, worker, string([]byte{0xff, 0, 'x'}))
			channelSubscribe(t, lead, "team", messaging.ChannelOptions{})
			channelBodies(t, lead)
			broadcast(t, lead, id, "next", 2)
			channelBodies(t, lead)
			channelBodies(t, owner, "next")
			channelBodies(t, worker, string([]byte{0xff, 0, 'x'}), "next")
			for _, name := range []string{"", strings.Repeat("x", 129), string([]byte{0xff})} {
				if _, err := owner.Subscribe(t.Context(), name, messaging.ChannelOptions{}); !errors.Is(err, messaging.ErrInvalidArgument) {
					t.Fatalf("invalid name %q: %v", name, err)
				}
			}
			if _, err := owner.Subscribe(t.Context(), "bad-options", messaging.ChannelOptions{Urgency: 99}); !errors.Is(err, messaging.ErrInvalidArgument) {
				t.Fatal(err)
			}
			if got := queueInfo(t, b, id).Subscribers; got != 3 {
				t.Fatalf("conflict/invalid subscribe changed membership: %d", got)
			}
		})
	}
}

func TestChannelDefaultsLimitsAndEcho(t *testing.T) {
	for _, backend := range []string{"embedded", "remote"} {
		t.Run(backend, func(t *testing.T) {
			cfg := queueConfig()
			cfg.DefaultChannelUrgency = messaging.Urgent
			cfg.DefaultChannelEcho = true
			cfg.Limits.MaxChannels = 2
			b := contractBroker(t, backend, cfg)
			a := registered(t, b, "a")
			other := registered(t, b, "other")
			defaults := channelSubscribe(t, a, "defaults", messaging.ChannelOptions{})
			no := false
			quiet := channelSubscribe(t, a, "quiet", messaging.ChannelOptions{Urgency: messaging.Normal, Echo: &no})
			if q := queueInfo(t, b, defaults); q.Urgency != messaging.Urgent || !q.Echo {
				t.Fatalf("configured defaults %+v", q)
			}
			if q := queueInfo(t, b, quiet); q.Urgency != messaging.Normal || q.Echo {
				t.Fatalf("creation overrides %+v", q)
			}
			if _, err := other.Subscribe(t.Context(), "full", messaging.ChannelOptions{}); !errors.Is(err, messaging.ErrFull) {
				t.Fatal("channel limit:", err)
			}
			if r, err := a.Publish(t.Context(), quiet, messaging.Outgoing{Body: "no recipients"}); !errors.Is(err, messaging.ErrNoRecipients) || r != (messaging.Receipt{}) {
				t.Fatalf("no recipients %+v %v", r, err)
			}
			channelSubscribe(t, other, "quiet", messaging.ChannelOptions{})
			channelBodies(t, other)
			broadcast(t, a, quiet, "worker", 1)
			broadcast(t, a, defaults, "self", 1)
			if ms := channelBodies(t, a, "self"); ms[0].Urgency != messaging.Urgent {
				t.Fatal("channel default urgency not applied")
			}
			channelBodies(t, other, "worker")
		})
	}
}

func TestChannelQuotaAtomicity(t *testing.T) {
	for _, backend := range []string{"embedded", "remote"} {
		for _, bound := range []string{"inbox-count", "inbox-bytes", "global-count", "global-bytes", "empty-body"} {
			t.Run(backend+"/"+bound, func(t *testing.T) {
				cfg := queueConfig()
				body := "xy"
				switch bound {
				case "inbox-count":
					cfg.Limits.MaxInboxMessages = 1
				case "inbox-bytes":
					cfg.Limits.MaxInboxBytes = 3
				case "global-count", "empty-body":
					cfg.Limits.MaxPendingMessages = 2
				case "global-bytes":
					cfg.Limits.MaxPendingBytes = 5
				}
				if bound == "empty-body" {
					body = ""
				}
				b := contractBroker(t, backend, cfg)
				lead := registered(t, b, "lead")
				a := registered(t, b, "a")
				other := registered(t, b, "other")
				id := channelSubscribe(t, a, "team", messaging.ChannelOptions{})
				channelSubscribe(t, other, "team", messaging.ChannelOptions{})
				published(t, lead, a.Inbox(), "xy", messaging.Normal)
				if r, err := lead.Publish(t.Context(), id, messaging.Outgoing{Body: body}); !errors.Is(err, messaging.ErrFull) || r != (messaging.Receipt{}) {
					t.Fatalf("quota admission %+v %v", r, err)
				}
				channelBodies(t, a, "xy")
				channelBodies(t, other)
				if _, err := a.Consume(t.Context(), readOptions(), func(context.Context, []messaging.Message) error { return nil }); err != nil {
					t.Fatal(err)
				}
				broadcast(t, lead, id, body, 2)
				channelBodies(t, a, body)
				channelBodies(t, other, body)
			})
		}
	}
}

func TestChannelConcurrentCreateAndCommitMembership(t *testing.T) {
	t.Run("converge", func(t *testing.T) {
		var creates atomic.Int32
		g := startBroker(t, func(c *broker.Config) {
			c.MaxClients = 32
			c.Messaging.Callbacks.OnEvent = func(ec messaging.EventContext) {
				if ec.Event.Kind == messaging.QueueCreated {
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
				id, err := a.Subscribe(t.Context(), "team", messaging.ChannelOptions{})
				results <- outcome{id, err}
			}()
		}
		close(start)
		var id messaging.QueueID
		for range agents {
			select {
			case r := <-results:
				if r.err != nil {
					t.Fatal(r.err)
				}
				if id == "" {
					id = r.id
				}
				if r.id != id {
					t.Fatal("concurrent creation diverged")
				}
			case <-t.Context().Done():
				t.Fatal(t.Context().Err())
			}
		}
		if q := queueInfo(t, clients[0], id); q.Subscribers != 16 || creates.Load() != 1 {
			t.Fatalf("concurrent create %+v events=%d", q, creates.Load())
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
		id := channelSubscribe(t, old, "team", messaging.ChannelOptions{})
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

func TestChannelOwnershipPolicyAndByteIdentity(t *testing.T) {
	for _, backend := range []string{"embedded", "remote"} {
		t.Run(backend, func(t *testing.T) {
			cfg := queueConfig()
			cfg.Callbacks.Authorize = func(op messaging.OperationContext) error {
				if op.Channel != nil {
					name := op.Channel.Name
					if op.Operation == messaging.CreateOperation && name == "no-create" || op.Operation == messaging.SubscribeOperation && name == "no-subscribe" {
						return messaging.ErrDenied
					}
					if op.Operation == messaging.QueuesOperation && op.AgentID == "viewer" {
						if name == "hidden" {
							return messaging.ErrDenied
						}
						if name == "broken" {
							return messaging.ErrInvalidArgument
						}
					}
					op.Channel.Name = "changed"
					op.Channel.OwnerID = "forged"
				}
				return messaging.DefaultAuthorize(op)
			}
			b := contractBroker(t, backend, cfg)
			ownerID := string([]byte{'o', 0xff, 0, 'r'})
			owner := registered(t, b, ownerID)
			viewer := registered(t, b, "viewer")
			id := channelSubscribe(t, owner, "visible", messaging.ChannelOptions{})
			channelSubscribe(t, owner, "hidden", messaging.ChannelOptions{})
			for _, name := range []string{"no-create", "no-subscribe"} {
				if _, err := owner.Subscribe(t.Context(), name, messaging.ChannelOptions{}); !errors.Is(err, messaging.ErrDenied) {
					t.Fatal("denied creation", err)
				}
			}
			if q := queueInfo(t, b, id); q.OwnerID != ownerID || q.Name != "visible" {
				t.Fatalf("owner bytes / immutable metadata %+v", q)
			}
			if qs, err := viewer.Queues(t.Context()); err != nil || len(qs) != 1 || qs[0].ID != id {
				t.Fatalf("discovery %+v %v", qs, err)
			}
			if err := viewer.DeleteQueue(t.Context(), id, messaging.DeleteOptions{}); !errors.Is(err, messaging.ErrDenied) {
				t.Fatal("nonowner deletion", err)
			}
			channelSubscribe(t, owner, "broken", messaging.ChannelOptions{})
			if _, err := viewer.Queues(t.Context()); !errors.Is(err, messaging.ErrInvalidArgument) {
				t.Fatal("discovery non-denial error", err)
			}
			if err := b.Unregister(t.Context(), ownerID); err != nil {
				t.Fatal(err)
			}
			fresh := registered(t, b, ownerID)
			if q := queueInfo(t, b, id); q.Subscribers != 0 || q.OwnerID != ownerID {
				t.Fatalf("orphan %+v", q)
			}
			if err := fresh.DeleteQueue(t.Context(), id, messaging.DeleteOptions{}); !errors.Is(err, messaging.ErrDenied) {
				t.Fatal("reused identity took ownership", err)
			}
			if err := b.DeleteQueue(t.Context(), id, messaging.DeleteOptions{}); err != nil {
				t.Fatal("host administration", err)
			}
			replacement := channelSubscribe(t, fresh, "visible", messaging.ChannelOptions{})
			if replacement == id {
				t.Fatal("deleted queue ID reused")
			}
			if _, err := fresh.Publish(t.Context(), id, messaging.Outgoing{}); !errors.Is(err, messaging.ErrUnknownQueue) {
				t.Fatal("stale destination", err)
			}
			for _, remove := range []func() error{func() error { return fresh.Unsubscribe(t.Context(), fresh.Inbox()) }, func() error { return b.DeleteQueue(t.Context(), fresh.Inbox(), messaging.DeleteOptions{Discard: true}) }} {
				if err := remove(); err == nil {
					t.Fatal("channel API deleted inbox")
				}
			}
		})
	}
}

func TestConcurrentChannelSettingsChooseOneWinner(t *testing.T) {
	for _, backend := range []string{"embedded", "remote"} {
		t.Run(backend, func(t *testing.T) {
			var b, other messaging.Broker
			if backend == "remote" {
				g := startBroker(t, nil)
				b, other = g.client(t), g.client(t)
			} else {
				b = contractBroker(t, backend, queueConfig())
				other = b
			}
			agents := []messaging.Agent{registered(t, b, "urgent"), registered(t, other, "normal")}
			start := make(chan struct{})
			type outcome struct {
				id  messaging.QueueID
				err error
			}
			results := make(chan outcome, 2)
			for i, a := range agents {
				go func() {
					<-start
					id, err := a.Subscribe(t.Context(), "team", messaging.ChannelOptions{Urgency: []messaging.Urgency{messaging.Urgent, messaging.Normal}[i]})
					results <- outcome{id, err}
				}()
			}
			close(start)
			var good messaging.QueueID
			var conflicts int
			for range agents {
				select {
				case r := <-results:
					if r.err == nil {
						if good != "" {
							t.Fatal("conflicting creations both succeeded")
						}
						good = r.id
					} else if errors.Is(r.err, messaging.ErrConflict) && r.id == "" {
						conflicts++
					} else {
						t.Fatalf("unexpected outcome %+v", r)
					}
				case <-time.After(8 * time.Second):
					t.Fatal("concurrent subscription stuck")
				}
			}
			if good == "" || conflicts != 1 || queueInfo(t, b, good).Subscribers != 1 {
				t.Fatal("conflicting creation changed membership")
			}
			q := queueInfo(t, b, good)
			if q.OwnerID == "urgent" && q.Urgency != messaging.Urgent || q.OwnerID == "normal" && q.Urgency != messaging.Normal {
				t.Fatalf("winner's settings lost %+v", q)
			}
		})
	}
}
