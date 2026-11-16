package embedded_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/tfukaza/zenloop/sdk/messaging"
)

func subscribe(t *testing.T, ctx context.Context, a messaging.Agent, name string, opts messaging.ChannelOptions) messaging.QueueID {
	t.Helper()
	id, err := a.Subscribe(ctx, name, opts)
	if err != nil || id == "" {
		t.Fatalf("subscribe %q: %q %v", name, id, err)
	}
	return id
}

func channelInfo(t *testing.T, ctx context.Context, b messaging.Broker, id messaging.QueueID) messaging.QueueInfo {
	t.Helper()
	queues, err := b.Queues(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range queues {
		if q.ID == id {
			return q
		}
	}
	t.Fatalf("channel %q missing from %v", id, queues)
	return messaging.QueueInfo{}
}

func pendingBodies(t *testing.T, ctx context.Context, a messaging.Agent, want ...string) []messaging.Message {
	t.Helper()
	batch, err := a.Peek(ctx, options())
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(batch))
	for _, m := range batch {
		got = append(got, m.Body)
	}
	if !reflect.DeepEqual(got, append([]string{}, want...)) {
		t.Fatalf("%s pending %q, want %q", a.ID(), got, want)
	}
	return batch
}

func awaitSignal(t *testing.T, ctx context.Context, signal <-chan struct{}) {
	t.Helper()
	select {
	case <-signal:
	case <-ctx.Done():
		t.Fatal("signal not received:", ctx.Err())
	}
}

// reserveChannelBatch holds a real save callback. Its release cleanup runs before
// the worker join, including assertion failures in the calling test.
func reserveChannelBatch(t *testing.T, ctx context.Context, a messaging.Agent, opts messaging.ReadOptions, saveErr error) (<-chan error, func()) {
	t.Helper()
	entered := make(chan struct{})
	release, open := gate(t)
	done, _ := asynchronous(t, ctx, func(c context.Context) error {
		_, err := a.Consume(c, opts, func(c context.Context, batch []messaging.Message) error {
			close(entered)
			select {
			case <-release:
				return saveErr
			case <-c.Done():
				return c.Err()
			}
		})
		return err
	})
	t.Cleanup(open)
	awaitSignal(t, ctx, entered)
	return done, open
}

func TestChannelDefaultsOptionsAndSnapshots(t *testing.T) {
	b, ctx := setup(t, config())
	a := register(t, ctx, b, "a")
	other := register(t, ctx, b, "b")
	id := subscribe(t, ctx, a, "team", messaging.ChannelOptions{})
	if again := subscribe(t, ctx, a, "team", messaging.ChannelOptions{}); again != id {
		t.Fatal("idempotent subscription changed queue ID")
	}
	if joined := subscribe(t, ctx, other, "team", messaging.ChannelOptions{}); joined != id {
		t.Fatal("same name created another channel")
	}
	q := channelInfo(t, ctx, b, id)
	if q.Name != "team" || q.OwnerID != "a" || q.Subscribers != 2 || q.Urgency != messaging.Normal || q.Echo || q.Closing {
		t.Fatalf("channel info: %+v", q)
	}
	q.Name, q.OwnerID, q.Subscribers, q.Urgency, q.Echo = "changed", "b", 99, messaging.Urgent, true
	q = channelInfo(t, ctx, b, id)
	if q.Name != "team" || q.OwnerID != "a" || q.Subscribers != 2 || q.Urgency != messaging.Normal || q.Echo {
		t.Fatalf("snapshot mutation changed channel: %+v", q)
	}
	yes := true
	for _, opts := range []messaging.ChannelOptions{{Urgency: messaging.Urgent}, {Echo: &yes}} {
		if _, err := other.Subscribe(ctx, "team", opts); !errors.Is(err, messaging.ErrConflict) {
			t.Fatal("conflicting channel options:", err)
		}
	}
	if q := channelInfo(t, ctx, b, id); q.Subscribers != 2 {
		t.Fatalf("conflict changed membership: %+v", q)
	}
	if id2 := subscribe(t, ctx, a, "Team", messaging.ChannelOptions{}); id2 == id {
		t.Fatal("channel names must be case-sensitive")
	}
	for _, name := range []string{"", strings.Repeat("x", 129), string([]byte{0xff})} {
		if _, err := a.Subscribe(ctx, name, messaging.ChannelOptions{}); !errors.Is(err, messaging.ErrInvalidArgument) {
			t.Fatalf("invalid name %q: %v", name, err)
		}
	}
	if _, err := a.Subscribe(ctx, "invalid", messaging.ChannelOptions{Urgency: 3}); !errors.Is(err, messaging.ErrInvalidArgument) {
		t.Fatal(err)
	}
	queues, err := b.Queues(ctx)
	if err != nil || len(queues) != 2 {
		t.Fatalf("invalid subscriptions created channels: %v %v", queues, err)
	}
}

func TestChannelConfiguredDefaultsAndLimit(t *testing.T) {
	cfg := config()
	cfg.DefaultChannelUrgency = messaging.Urgent
	cfg.DefaultChannelEcho = true
	cfg.Limits.MaxChannels = 2
	b, ctx := setup(t, cfg)
	a := register(t, ctx, b, "a")
	other := register(t, ctx, b, "b")
	defaultID := subscribe(t, ctx, a, "defaults", messaging.ChannelOptions{})
	no := false
	overrideID := subscribe(t, ctx, a, "overrides", messaging.ChannelOptions{Urgency: messaging.Normal, Echo: &no})
	if q := channelInfo(t, ctx, b, defaultID); q.Urgency != messaging.Urgent || !q.Echo {
		t.Fatalf("configured defaults: %+v", q)
	}
	if q := channelInfo(t, ctx, b, overrideID); q.Urgency != messaging.Normal || q.Echo {
		t.Fatalf("creation overrides: %+v", q)
	}
	if _, err := a.Subscribe(ctx, "full", messaging.ChannelOptions{}); !errors.Is(err, messaging.ErrFull) {
		t.Fatal(err)
	}
	if id := subscribe(t, ctx, other, "overrides", messaging.ChannelOptions{}); id != overrideID {
		t.Fatal("joining existing channel must work at channel-count limit")
	}
}

func TestConcurrentFirstSubscriptions(t *testing.T) {
	for _, conflict := range []bool{false, true} {
		t.Run(fmt.Sprint(conflict), func(t *testing.T) {
			b, ctx := setup(t, config())
			agents := []messaging.Agent{register(t, ctx, b, "a"), register(t, ctx, b, "b")}
			start, open := gate(t)
			defer open()
			type outcome struct {
				id  messaging.QueueID
				err error
			}
			got := make(chan outcome, 2)
			for i, a := range agents {
				done, _ := asynchronous(t, ctx, func(c context.Context) error {
					<-start
					opts := messaging.ChannelOptions{}
					if conflict {
						opts.Urgency = []messaging.Urgency{messaging.Urgent, messaging.Normal}[i]
					}
					id, err := a.Subscribe(c, "team", opts)
					got <- outcome{id, err}
					return nil
				})
				_ = done
			}
			open()
			outcomes := make([]outcome, 0, 2)
			for range 2 {
				select {
				case r := <-got:
					outcomes = append(outcomes, r)
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
			}
			queues, err := b.Queues(ctx)
			if err != nil || len(queues) != 1 {
				t.Fatalf("concurrent creation: %v %v", queues, err)
			}
			q := queues[0]
			if q.OwnerID != "a" && q.OwnerID != "b" {
				t.Fatal("wrong owner", q.OwnerID)
			}
			if conflict {
				var successes, conflicts int
				for _, r := range outcomes {
					if r.err == nil && r.id == q.ID {
						successes++
					} else if errors.Is(r.err, messaging.ErrConflict) && r.id == "" {
						conflicts++
					} else {
						t.Fatalf("unexpected outcome: %+v", r)
					}
				}
				if successes != 1 || conflicts != 1 || q.Subscribers != 1 {
					t.Fatalf("conflicting creations: %+v, %+v", outcomes, q)
				}
			} else if outcomes[0].err != nil || outcomes[1].err != nil || outcomes[0].id != q.ID || outcomes[1].id != q.ID || q.Subscribers != 2 {
				t.Fatalf("matching creations: %+v, %+v", outcomes, q)
			}
		})
	}
}

func TestChannelFanoutAndLateJoin(t *testing.T) {
	b, ctx := setup(t, config())
	p := register(t, ctx, b, "publisher")
	a := register(t, ctx, b, "a")
	other := register(t, ctx, b, "b")
	late := register(t, ctx, b, "late")
	id := subscribe(t, ctx, a, "team", messaging.ChannelOptions{})
	subscribe(t, ctx, other, "team", messaging.ChannelOptions{})
	first, err := p.Publish(ctx, id, messaging.Outgoing{Body: "one"})
	if err != nil || first.Recipients != 2 || first.MessageID == "" || first.Queue != id {
		t.Fatalf("fanout receipt: %+v %v", first, err)
	}
	for _, member := range []messaging.Agent{a, other} {
		batch := pendingBodies(t, ctx, member, "one")
		if batch[0].ID != first.MessageID || batch[0].Queue != id || batch[0].From != p.ID() || batch[0].Urgency != messaging.Normal {
			t.Fatalf("channel delivery: %+v", batch)
		}
	}
	if n, err := a.Consume(ctx, options(), func(_ context.Context, batch []messaging.Message) error {
		batch[0] = messaging.Message{Body: "changed"}
		return nil
	}); err != nil || n != 1 {
		t.Fatalf("consume one subscriber: %d %v", n, err)
	}
	pendingBodies(t, ctx, other, "one")
	subscribe(t, ctx, late, "team", messaging.ChannelOptions{})
	pendingBodies(t, ctx, late)
	second, err := p.Publish(ctx, id, messaging.Outgoing{Body: "two"})
	if err != nil || second.Recipients != 3 || second.MessageID == first.MessageID {
		t.Fatalf("second receipt: %+v %v", second, err)
	}
	pendingBodies(t, ctx, a, "two")
	pendingBodies(t, ctx, other, "one", "two")
	pendingBodies(t, ctx, late, "two")
	pendingBodies(t, ctx, p)
	if direct := publish(t, ctx, p, p, "direct", messaging.Unspecified); direct.Recipients != 1 {
		t.Fatalf("direct recipient count: %+v", direct)
	}
}

func TestChannelEchoAndNoRecipients(t *testing.T) {
	b, ctx := setup(t, config())
	a := register(t, ctx, b, "a")
	other := register(t, ctx, b, "b")
	id := subscribe(t, ctx, a, "quiet", messaging.ChannelOptions{})
	if r, err := a.Publish(ctx, id, messaging.Outgoing{Body: "lost"}); !errors.Is(err, messaging.ErrNoRecipients) || r != (messaging.Receipt{}) {
		t.Fatalf("zero recipients: %+v %v", r, err)
	}
	subscribe(t, ctx, other, "quiet", messaging.ChannelOptions{})
	pendingBodies(t, ctx, other)
	if r, err := a.Publish(ctx, id, messaging.Outgoing{Body: "other only"}); err != nil || r.Recipients != 1 {
		t.Fatalf("echo disabled: %+v %v", r, err)
	}
	pendingBodies(t, ctx, a)
	pendingBodies(t, ctx, other, "other only")
	yes := true
	echo := subscribe(t, ctx, a, "echo", messaging.ChannelOptions{Echo: &yes})
	if r, err := a.Publish(ctx, echo, messaging.Outgoing{Body: "self"}); err != nil || r.Recipients != 1 {
		t.Fatalf("echo enabled: %+v %v", r, err)
	}
	pendingBodies(t, ctx, a, "self")
}

func TestChannelFanoutQuotaAtomicity(t *testing.T) {
	for _, kind := range []string{"inbox-count", "inbox-bytes", "global-count", "global-bytes", "empty-body-count"} {
		t.Run(kind, func(t *testing.T) {
			cfg := config()
			body := "xy"
			switch kind {
			case "inbox-count":
				cfg.Limits.MaxInboxMessages = 1
			case "inbox-bytes":
				cfg.Limits.MaxInboxBytes = 3
			case "global-count", "empty-body-count":
				cfg.Limits.MaxPendingMessages = 2
			case "global-bytes":
				cfg.Limits.MaxPendingBytes = 5
			}
			if kind == "empty-body-count" {
				body = ""
			}
			b, ctx := setup(t, cfg)
			p := register(t, ctx, b, "publisher")
			a := register(t, ctx, b, "a")
			other := register(t, ctx, b, "b")
			id := subscribe(t, ctx, a, "team", messaging.ChannelOptions{})
			subscribe(t, ctx, other, "team", messaging.ChannelOptions{})
			publish(t, ctx, p, a, "xy", messaging.Normal)
			if r, err := p.Publish(ctx, id, messaging.Outgoing{Body: body}); !errors.Is(err, messaging.ErrFull) || r != (messaging.Receipt{}) {
				t.Fatalf("%s admission: %+v %v", kind, r, err)
			}
			pendingBodies(t, ctx, a, "xy")
			pendingBodies(t, ctx, other)
			if n, err := a.Consume(ctx, options(), func(context.Context, []messaging.Message) error { return nil }); n != 1 || err != nil {
				t.Fatalf("free capacity: %d %v", n, err)
			}
			if r, err := p.Publish(ctx, id, messaging.Outgoing{Body: body}); err != nil || r.Recipients != 2 {
				t.Fatalf("retry after freeing capacity: %+v %v", r, err)
			}
			pendingBodies(t, ctx, a, body)
			pendingBodies(t, ctx, other, body)
		})
	}
}

func TestChannelPublishHooksAndCommitMembership(t *testing.T) {
	entered := make(chan struct{})
	release, open := gate(t)
	defer open()
	var calls atomic.Int32
	cfg := config()
	cfg.Callbacks.PreparePublish = func(pc messaging.PublishContext) (messaging.Outgoing, error) {
		calls.Add(1)
		close(entered)
		select {
		case <-release:
		case <-pc.Done():
			return messaging.Outgoing{}, pc.Err()
		}
		return messaging.Outgoing{Body: "replacement", Urgency: messaging.Urgent}, nil
	}
	b, ctx := setup(t, cfg)
	p := register(t, ctx, b, "publisher")
	a := register(t, ctx, b, "a")
	other := register(t, ctx, b, "b")
	id := subscribe(t, ctx, a, "team", messaging.ChannelOptions{})
	var receipt messaging.Receipt
	done, _ := asynchronous(t, ctx, func(c context.Context) error {
		var err error
		receipt, err = p.Publish(c, id, messaging.Outgoing{Body: "held"})
		return err
	})
	awaitSignal(t, ctx, entered)
	if err := a.Unsubscribe(ctx, id); err != nil {
		t.Fatal(err)
	}
	subscribe(t, ctx, other, "team", messaging.ChannelOptions{})
	open()
	if err := result(t, ctx, done); err != nil || receipt.Recipients != 1 || calls.Load() != 1 {
		t.Fatalf("publication callback: %+v calls=%d %v", receipt, calls.Load(), err)
	}
	pendingBodies(t, ctx, a)
	batch := pendingBodies(t, ctx, other, "replacement")
	if batch[0].Urgency != messaging.Urgent || batch[0].ID != receipt.MessageID {
		t.Fatalf("transformed publication: %+v", batch)
	}
}

func TestChannelOwnershipDepartureAndStaleIDs(t *testing.T) {
	b, ctx := setup(t, config())
	owner := register(t, ctx, b, "owner")
	other := register(t, ctx, b, "other")
	id := subscribe(t, ctx, owner, "team", messaging.ChannelOptions{})
	subscribe(t, ctx, other, "team", messaging.ChannelOptions{})
	if err := other.DeleteQueue(ctx, id, messaging.DeleteOptions{}); !errors.Is(err, messaging.ErrDenied) {
		t.Fatal("nonowner delete:", err)
	}
	if _, err := other.Publish(ctx, id, messaging.Outgoing{Body: "owner pending"}); err != nil {
		t.Fatal(err)
	}
	if err := b.Unregister(ctx, owner.ID()); err != nil {
		t.Fatal(err)
	}
	if q := channelInfo(t, ctx, b, id); q.OwnerID != "owner" || q.Subscribers != 1 {
		t.Fatalf("owner departure: %+v", q)
	}
	fresh := register(t, ctx, b, "owner")
	if err := fresh.DeleteQueue(ctx, id, messaging.DeleteOptions{}); !errors.Is(err, messaging.ErrDenied) {
		t.Fatal("new registration reclaimed ownership:", err)
	}
	if r, err := fresh.Publish(ctx, id, messaging.Outgoing{Body: "survives"}); err != nil || r.Recipients != 1 {
		t.Fatalf("surviving channel: %+v %v", r, err)
	}
	pendingBodies(t, ctx, other, "survives")
	if err := b.DeleteQueue(ctx, id, messaging.DeleteOptions{}); !errors.Is(err, messaging.ErrNotEmpty) {
		t.Fatal("unread deletion:", err)
	}
	if err := b.DeleteQueue(ctx, id, messaging.DeleteOptions{Discard: true}); err != nil {
		t.Fatal(err)
	}
	pendingBodies(t, ctx, other)
	newID := subscribe(t, ctx, fresh, "team", messaging.ChannelOptions{})
	if id == newID {
		t.Fatal("deleted channel ID reused")
	}
	if _, err := fresh.Publish(ctx, id, messaging.Outgoing{}); !errors.Is(err, messaging.ErrUnknownQueue) {
		t.Fatal("stale publication:", err)
	}
	if err := fresh.Unsubscribe(ctx, id); !errors.Is(err, messaging.ErrUnknownQueue) {
		t.Fatal("stale unsubscribe:", err)
	}
	for _, remove := range []func() error{
		func() error { return fresh.DeleteQueue(ctx, fresh.Inbox(), messaging.DeleteOptions{Discard: true}) },
		func() error { return b.DeleteQueue(ctx, fresh.Inbox(), messaging.DeleteOptions{Discard: true}) },
		func() error { return fresh.Unsubscribe(ctx, fresh.Inbox()) },
	} {
		if err := remove(); err == nil {
			t.Fatal("channel API removed a private inbox")
		}
	}
	publish(t, ctx, fresh, fresh, "inbox remains", messaging.Unspecified)
	pendingBodies(t, ctx, fresh, "inbox remains")
}

func TestChannelUnsubscribePreservesDirectFIFO(t *testing.T) {
	b, ctx := setup(t, config())
	p := register(t, ctx, b, "publisher")
	a := register(t, ctx, b, "a")
	id := subscribe(t, ctx, a, "team", messaging.ChannelOptions{})
	publish(t, ctx, p, a, "before", messaging.Normal)
	if _, err := p.Publish(ctx, id, messaging.Outgoing{Body: "channel"}); err != nil {
		t.Fatal(err)
	}
	publish(t, ctx, p, a, "after", messaging.Normal)
	if err := a.Unsubscribe(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := a.Unsubscribe(ctx, id); err != nil {
		t.Fatal("absent membership should be idempotent:", err)
	}
	pendingBodies(t, ctx, a, "before", "after")
	if q := channelInfo(t, ctx, b, id); q.Subscribers != 0 {
		t.Fatalf("membership retained: %+v", q)
	}
	subscribe(t, ctx, a, "team", messaging.ChannelOptions{})
	pendingBodies(t, ctx, a, "before", "after")
}

func TestChannelPolicyAndOwnedMetadata(t *testing.T) {
	var mu sync.Mutex
	var operations []messaging.Operation
	var ownerSnapshots []bool
	policyFailure := errors.New("policy failure")
	cfg := config()
	cfg.Callbacks.Authorize = func(op messaging.OperationContext) error {
		mu.Lock()
		defer mu.Unlock()
		operations = append(operations, op.Operation)
		if op.Channel != nil {
			name := op.Channel.Name
			if op.Operation == messaging.QueuesOperation && op.AgentID == "viewer" {
				if name == "hidden" {
					return messaging.ErrDenied
				}
				if name == "broken" {
					return policyFailure
				}
			}
			if op.Operation == messaging.CreateOperation && name == "no-create" || op.Operation == messaging.SubscribeOperation && name == "no-subscribe" {
				return messaging.ErrDenied
			}
			if op.Operation == messaging.DeleteQueueOperation && op.AgentID == "owner" {
				ownerSnapshots = append(ownerSnapshots, op.IsOwner)
			}
			op.Channel.Name, op.Channel.OwnerID, op.Channel.Echo = "mutated", "viewer", true
		}
		return messaging.DefaultAuthorize(op)
	}
	b, ctx := setup(t, cfg)
	owner := register(t, ctx, b, "owner")
	viewer := register(t, ctx, b, "viewer")
	visible := subscribe(t, ctx, owner, "visible", messaging.ChannelOptions{})
	subscribe(t, ctx, owner, "hidden", messaging.ChannelOptions{})
	for _, name := range []string{"no-create", "no-subscribe"} {
		if _, err := owner.Subscribe(ctx, name, messaging.ChannelOptions{}); !errors.Is(err, messaging.ErrDenied) {
			t.Fatalf("denied %s: %v", name, err)
		}
	}
	queues, err := viewer.Queues(ctx)
	if err != nil || len(queues) != 1 || queues[0].ID != visible {
		t.Fatalf("filtered discovery: %v %v", queues, err)
	}
	if q := channelInfo(t, ctx, b, visible); q.Name != "visible" || q.OwnerID != "owner" || q.Echo {
		t.Fatalf("policy mutated metadata: %+v", q)
	}
	subscribe(t, ctx, owner, "broken", messaging.ChannelOptions{})
	if _, err := viewer.Queues(ctx); !errors.Is(err, policyFailure) {
		t.Fatal("discovery suppressed non-denial policy error:", err)
	}
	if err := owner.DeleteQueue(ctx, visible, messaging.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := b.Unregister(ctx, owner.ID()); err != nil {
		t.Fatal(err)
	}
	fresh := register(t, ctx, b, "owner")
	all, err := b.Queues(ctx)
	if err != nil || len(all) != 2 {
		t.Fatalf("denied creation left a channel: %v %v", all, err)
	}
	if err := fresh.DeleteQueue(ctx, all[0].ID, messaging.DeleteOptions{}); !errors.Is(err, messaging.ErrDenied) {
		t.Fatal("fresh identity ownership:", err)
	}
	mu.Lock()
	beforeHost := len(operations)
	ownership := append([]bool(nil), ownerSnapshots...)
	mu.Unlock()
	if !reflect.DeepEqual(ownership, []bool{true, false}) {
		t.Fatalf("ownership metadata: %v", ownership)
	}
	if err := b.DeleteQueue(ctx, all[0].ID, messaging.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(operations) != beforeHost {
		t.Fatal("host management passed through agent policy")
	}
}
