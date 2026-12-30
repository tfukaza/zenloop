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

func createChannel(t *testing.T, ctx context.Context, a messaging.Agent, name string, opts messaging.ChannelOptions) messaging.QueueID {
	t.Helper()
	id, err := a.CreateChannel(ctx, name, opts)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func subscribe(t *testing.T, ctx context.Context, a messaging.Agent, name string, opts messaging.ChannelOptions) messaging.QueueID {
	t.Helper()
	id, err := a.Subscribe(ctx, name, opts)
	if err != nil || id == "" {
		t.Fatalf("subscribe %q: %q %v", name, id, err)
	}
	return id
}

func channelInfo(t *testing.T, ctx context.Context, b messaging.Broker, id messaging.QueueID) messaging.ChannelInfo {
	t.Helper()
	queues, err := b.Channels(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range queues {
		if q.ID == id {
			return q
		}
	}
	t.Fatalf("channel %q missing from %v", id, queues)
	return messaging.ChannelInfo{}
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
	id := createChannel(t, ctx, a, "team", messaging.ChannelOptions{})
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
	listed, err := b.Channels(ctx)
	if err != nil || len(listed) != 1 {
		t.Fatalf("listed channels: %+v %v", listed, err)
	}
	listed[0].Name, listed[0].OwnerID, listed[0].Subscribers, listed[0].Urgency, listed[0].Echo = "changed", "b", 99, messaging.Urgent, true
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
	if id2 := createChannel(t, ctx, a, "Team", messaging.ChannelOptions{}); id2 == id {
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
	queues, err := b.Channels(ctx)
	if err != nil || len(queues) != 2 {
		t.Fatalf("invalid subscriptions created channels: %v %v", queues, err)
	}
}

func TestConcurrentChannelCreation(t *testing.T) {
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
					id, err := a.CreateChannel(c, "team", opts)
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
			queues, err := b.Channels(ctx)
			if err != nil || len(queues) != 1 {
				t.Fatalf("concurrent creation: %v %v", queues, err)
			}
			q := queues[0]
			if q.OwnerID != "a" && q.OwnerID != "b" {
				t.Fatal("wrong owner", q.OwnerID)
			}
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
				t.Fatalf("concurrent creations: %+v, %+v", outcomes, q)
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
	id := createChannel(t, ctx, a, "team", messaging.ChannelOptions{})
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
	id := createChannel(t, ctx, a, "quiet", messaging.ChannelOptions{})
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
	echo := createChannel(t, ctx, a, "echo", messaging.ChannelOptions{Echo: &yes})
	if r, err := a.Publish(ctx, echo, messaging.Outgoing{Body: "self"}); err != nil || r.Recipients != 1 {
		t.Fatalf("echo enabled: %+v %v", r, err)
	}
	pendingBodies(t, ctx, a, "self")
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
	id := createChannel(t, ctx, a, "team", messaging.ChannelOptions{})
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
	id := createChannel(t, ctx, owner, "team", messaging.ChannelOptions{})
	subscribe(t, ctx, other, "team", messaging.ChannelOptions{})
	if err := other.DeleteChannel(ctx, id, messaging.DeleteChannelOptions{}); !errors.Is(err, messaging.ErrDenied) {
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
	if err := fresh.DeleteChannel(ctx, id, messaging.DeleteChannelOptions{}); !errors.Is(err, messaging.ErrDenied) {
		t.Fatal("new registration reclaimed ownership:", err)
	}
	if r, err := fresh.Publish(ctx, id, messaging.Outgoing{Body: "survives"}); err != nil || r.Recipients != 1 {
		t.Fatalf("surviving channel: %+v %v", r, err)
	}
	pendingBodies(t, ctx, other, "survives")
	if err := b.DeleteChannel(ctx, id, messaging.DeleteChannelOptions{}); !errors.Is(err, messaging.ErrNotEmpty) {
		t.Fatal("unread deletion:", err)
	}
	if err := b.DeleteChannel(ctx, id, messaging.DeleteChannelOptions{Discard: true}); err != nil {
		t.Fatal(err)
	}
	pendingBodies(t, ctx, other)
	newID := createChannel(t, ctx, fresh, "team", messaging.ChannelOptions{})
	if id == newID {
		t.Fatal("deleted channel ID reused")
	}
	if _, err := fresh.Publish(ctx, id, messaging.Outgoing{}); !errors.Is(err, messaging.ErrUnknownChannel) {
		t.Fatal("stale publication:", err)
	}
	if err := fresh.Unsubscribe(ctx, id); !errors.Is(err, messaging.ErrUnknownChannel) {
		t.Fatal("stale unsubscribe:", err)
	}
	for _, remove := range []func() error{
		func() error {
			return fresh.DeleteChannel(ctx, fresh.Inbox(), messaging.DeleteChannelOptions{Discard: true})
		},
		func() error {
			return b.DeleteChannel(ctx, fresh.Inbox(), messaging.DeleteChannelOptions{Discard: true})
		},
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
	id := createChannel(t, ctx, a, "team", messaging.ChannelOptions{})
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
			if op.Operation == messaging.ListChannelsOperation && op.AgentID == "viewer" {
				if name == "hidden" {
					return messaging.ErrDenied
				}
				if name == "broken" {
					return policyFailure
				}
			}
			if op.Operation == messaging.CreateChannelOperation && name == "no-create" || op.Operation == messaging.SubscribeOperation && name == "no-subscribe" {
				return messaging.ErrDenied
			}
			if op.Operation == messaging.DeleteChannelOperation && op.AgentID == "owner" {
				ownerSnapshots = append(ownerSnapshots, op.IsOwner)
			}
			op.Channel.Name, op.Channel.OwnerID, op.Channel.Echo = "mutated", "viewer", true
		}
		return messaging.DefaultAuthorize(op)
	}
	b, ctx := setup(t, cfg)
	owner := register(t, ctx, b, "owner")
	viewer := register(t, ctx, b, "viewer")
	visible := createChannel(t, ctx, owner, "visible", messaging.ChannelOptions{})
	createChannel(t, ctx, owner, "hidden", messaging.ChannelOptions{})
	for _, name := range []string{"no-create", "no-subscribe"} {
		if _, err := owner.CreateChannel(ctx, name, messaging.ChannelOptions{}); !errors.Is(err, messaging.ErrDenied) {
			t.Fatalf("denied %s: %v", name, err)
		}
	}
	queues, err := viewer.Channels(ctx)
	if err != nil || len(queues) != 1 || queues[0].ID != visible {
		t.Fatalf("filtered discovery: %v %v", queues, err)
	}
	if q := channelInfo(t, ctx, b, visible); q.Name != "visible" || q.OwnerID != "owner" || q.Echo {
		t.Fatalf("policy mutated metadata: %+v", q)
	}
	createChannel(t, ctx, owner, "broken", messaging.ChannelOptions{})
	if _, err := viewer.Channels(ctx); !errors.Is(err, policyFailure) {
		t.Fatal("discovery suppressed non-denial policy error:", err)
	}
	if err := owner.DeleteChannel(ctx, visible, messaging.DeleteChannelOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := b.Unregister(ctx, owner.ID()); err != nil {
		t.Fatal(err)
	}
	fresh := register(t, ctx, b, "owner")
	all, err := b.Channels(ctx)
	if err != nil || len(all) != 2 {
		t.Fatalf("denied creation left a channel: %v %v", all, err)
	}
	if err := fresh.DeleteChannel(ctx, all[0].ID, messaging.DeleteChannelOptions{}); !errors.Is(err, messaging.ErrDenied) {
		t.Fatal("fresh identity ownership:", err)
	}
	mu.Lock()
	beforeHost := len(operations)
	ownership := append([]bool(nil), ownerSnapshots...)
	mu.Unlock()
	if !reflect.DeepEqual(ownership, []bool{true, false}) {
		t.Fatalf("ownership metadata: %v", ownership)
	}
	if err := b.DeleteChannel(ctx, all[0].ID, messaging.DeleteChannelOptions{}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(operations) != beforeHost {
		t.Fatal("host management passed through agent policy")
	}
}

// The shared contract covers unaffected saves; this case proves that an
// affected save makes Unsubscribe wait, observed through cancellation.
func TestCanceledUnsubscribeWaitingForSavePreservesMembership(t *testing.T) {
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
	id := createChannel(t, ctx, a, "team", messaging.ChannelOptions{})
	if _, err := p.Publish(ctx, id, messaging.Outgoing{Body: "channel"}); err != nil {
		t.Fatal(err)
	}
	publish(t, ctx, p, a, "direct-after", messaging.Normal)
	opts := options()
	opts.MaxMessages = 1
	saveDone, releaseSave := reserveChannelBatch(t, ctx, a, opts, nil)
	unsubscribe, cancelUnsubscribe := asynchronous(t, ctx, func(c context.Context) error { return a.Unsubscribe(c, id) })
	awaitSignal(t, ctx, admitted)
	cancelUnsubscribe()
	if err := result(t, ctx, unsubscribe); !errors.Is(err, context.Canceled) {
		t.Fatal("unsubscribe removed an active save instead of waiting:", err)
	}
	if q := channelInfo(t, ctx, b, id); q.Subscribers != 1 {
		t.Fatalf("canceled unsubscribe changed membership: %+v", q)
	}
	pendingBodies(t, ctx, a, "channel", "direct-after")
	publish(t, ctx, p, a, "later", messaging.Normal)
	releaseSave()
	if err := result(t, ctx, saveDone); err != nil {
		t.Fatal(err)
	}
	if err := a.Unsubscribe(ctx, id); err != nil {
		t.Fatal(err)
	}
	pendingBodies(t, ctx, a, "direct-after", "later")
	if q := channelInfo(t, ctx, b, id); q.Subscribers != 0 {
		t.Fatalf("unsubscribe failed: %+v", q)
	}
}

func TestChannelDeletionPreservesUnrelatedReservation(t *testing.T) {
	b, ctx := setup(t, config())
	p := register(t, ctx, b, "publisher")
	a := register(t, ctx, b, "a")
	id := createChannel(t, ctx, a, "team", messaging.ChannelOptions{})
	publish(t, ctx, p, a, "reserved", messaging.Normal)
	if _, err := p.Publish(ctx, id, messaging.Outgoing{Body: "discard"}); err != nil {
		t.Fatal(err)
	}
	publish(t, ctx, p, a, "after", messaging.Normal)
	opts := options()
	opts.MaxMessages = 1
	done, release := reserveChannelBatch(t, ctx, a, opts, nil)
	if err := b.DeleteChannel(ctx, id, messaging.DeleteChannelOptions{Discard: true}); err != nil {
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
		if ec.Event.Kind == messaging.ChannelClosing {
			closing <- struct{}{}
		}
	}
	b, ctx := setup(t, cfg)
	owner := register(t, ctx, b, "owner")
	a := register(t, ctx, b, "a")
	id := createChannel(t, ctx, owner, "team", messaging.ChannelOptions{})
	subscribe(t, ctx, a, "team", messaging.ChannelOptions{})
	if _, err := owner.Publish(ctx, id, messaging.Outgoing{Body: "saved"}); err != nil {
		t.Fatal(err)
	}
	saveDone, release := reserveChannelBatch(t, ctx, a, options(), nil)
	unsubscribe, _ := asynchronous(t, ctx, func(c context.Context) error { return a.Unsubscribe(c, id) })
	awaitSignal(t, ctx, admitted)
	deletion, cancelDelete := asynchronous(t, ctx, func(c context.Context) error {
		return b.DeleteChannel(c, id, messaging.DeleteChannelOptions{Discard: true})
	})
	awaitSignal(t, ctx, closing)
	if err := result(t, ctx, unsubscribe); !errors.Is(err, messaging.ErrChannelClosing) {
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
	id := createChannel(t, ctx, owner, "team", messaging.ChannelOptions{})
	done, _ := asynchronous(t, ctx, func(c context.Context) error {
		_, err := p.Publish(c, id, messaging.Outgoing{Body: "held"})
		return err
	})
	awaitSignal(t, ctx, entered)
	if err := owner.DeleteChannel(ctx, id, messaging.DeleteChannelOptions{}); err != nil {
		t.Fatal(err)
	}
	newID := createChannel(t, ctx, owner, "team", messaging.ChannelOptions{})
	if newID == id {
		t.Fatal("recreated channel reused ID")
	}
	open()
	if err := result(t, ctx, done); !errors.Is(err, messaging.ErrUnknownChannel) {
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
	id := createChannel(t, ctx, owner, "team", messaging.ChannelOptions{})
	subscribe(t, ctx, owner, "team", messaging.ChannelOptions{})
	subscribe(t, ctx, a, "team", messaging.ChannelOptions{})
	subscribe(t, ctx, other, "team", messaging.ChannelOptions{})
	if _, err := owner.Publish(ctx, id, messaging.Outgoing{Body: "abc"}); err != nil {
		t.Fatal(err)
	}
	if err := a.Unsubscribe(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := owner.DeleteChannel(ctx, id, messaging.DeleteChannelOptions{Discard: true}); err != nil {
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
	for kind, want := range map[messaging.EventKind]int{messaging.ChannelCreated: 1, messaging.Subscribed: 3, messaging.Unsubscribed: 1, messaging.Published: 1, messaging.ChannelDeleted: 1} {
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
	id := createChannel(t, ctx, owner, "team", messaging.ChannelOptions{})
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
		if op.Operation == messaging.CreateChannelOperation {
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
		id, err = a.CreateChannel(c, "team", messaging.ChannelOptions{Echo: &echo})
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
		if ec.Event.Kind == messaging.ChannelClosing {
			closing <- struct{}{}
		}
	}
	b, ctx := setup(t, cfg)
	p := register(t, ctx, b, "publisher")
	a := register(t, ctx, b, "a")
	id := createChannel(t, ctx, a, "team", messaging.ChannelOptions{})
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
		return b.DeleteChannel(c, id, messaging.DeleteChannelOptions{Discard: true})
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
		if ec.Event.Kind == messaging.ChannelClosing {
			closing <- struct{}{}
		}
	}
	b, ctx := setup(t, cfg)
	p := register(t, ctx, b, "publisher")
	saving := register(t, ctx, b, "saving")
	reader := register(t, ctx, b, "reader")
	id := createChannel(t, ctx, saving, "team", messaging.ChannelOptions{})
	subscribe(t, ctx, reader, "team", messaging.ChannelOptions{})
	if _, err := p.Publish(ctx, id, messaging.Outgoing{Body: "channel"}); err != nil {
		t.Fatal(err)
	}
	saveDone, releaseSave := reserveChannelBatch(t, ctx, saving, options(), nil)
	deletion, cancelDelete := asynchronous(t, ctx, func(c context.Context) error {
		return b.DeleteChannel(c, id, messaging.DeleteChannelOptions{Discard: true})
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
		if ec.Event.Kind == messaging.ChannelClosing {
			closing <- struct{}{}
		}
	}
	b, ctx := setup(t, cfg)
	p := register(t, ctx, b, "publisher")
	a := register(t, ctx, b, "a")
	first := createChannel(t, ctx, a, "first", messaging.ChannelOptions{})
	second := createChannel(t, ctx, a, "second", messaging.ChannelOptions{})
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
	deletion, _ := asynchronous(t, ctx, func(c context.Context) error {
		return b.DeleteChannel(c, first, messaging.DeleteChannelOptions{Discard: true})
	})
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
	id := createChannel(t, ctx, a, "team", messaging.ChannelOptions{})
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
