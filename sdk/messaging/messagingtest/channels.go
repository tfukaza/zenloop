package messagingtest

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

	"github.com/tfukaza/zenloop/sdk/messaging"
)

func existingChannel(t *testing.T, newBackend Factory) {
	b := newBackend(t, queueConfig()).Broker
	host := registered(t, b, "host")
	member := registered(t, b, "member")
	opts := messaging.ChannelOptions{}
	if _, err := member.Subscribe(t.Context(), "review", opts); !errors.Is(err, messaging.ErrUnknownChannel) {
		t.Fatalf("join missing channel: %v", err)
	}
	if queues, err := b.Channels(t.Context()); err != nil || len(queues) != 0 {
		t.Fatalf("missing-channel join created a queue: %+v, %v", queues, err)
	}
	id, err := host.CreateChannel(t.Context(), "review", opts)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := member.CreateChannel(t.Context(), "review", opts); got != "" || !errors.Is(err, messaging.ErrConflict) {
		t.Fatalf("duplicate creation: %q, %v", got, err)
	}
	if queues, err := b.Channels(t.Context()); err != nil || len(queues) != 1 || queues[0].Subscribers != 1 || queues[0].OwnerID != host.ID() {
		t.Fatalf("duplicate creation changed owner or membership: %+v, %v", queues, err)
	}
	if joined, err := member.Subscribe(t.Context(), "review", opts); err != nil || joined != id {
		t.Fatalf("join existing channel: %q, %v", joined, err)
	}
	if queues, err := b.Channels(t.Context()); err != nil || len(queues) != 1 || queues[0].OwnerID != host.ID() || queues[0].Subscribers != 2 {
		t.Fatalf("channel membership after join: %+v, %v", queues, err)
	}
	receipt, err := host.Publish(t.Context(), id, messaging.Outgoing{Body: "review"})
	if err != nil || receipt.Recipients != 1 {
		t.Fatalf("channel receipt: %+v, %v", receipt, err)
	}
	if ms := pending(t, member); len(ms) != 1 || ms[0].ID != receipt.MessageID || ms[0].Queue != id || ms[0].Urgency != messaging.Normal {
		t.Fatalf("channel delivery: %+v", ms)
	}
}

func joinExistingDoesNotRecreateDeletedChannel(t *testing.T, newBackend Factory) {
	entered := make(chan struct{})
	release, open := unblock(t)
	var once sync.Once
	var creationAttempted atomic.Bool
	cfg := queueConfig()
	cfg.Callbacks.Authorize = func(op messaging.OperationContext) error {
		if op.AgentID == "joiner" {
			switch op.Operation {
			case messaging.CreateChannelOperation:
				creationAttempted.Store(true)
			case messaging.SubscribeOperation:
				once.Do(func() { close(entered) })
				select {
				case <-release:
				case <-op.Done():
					return op.Err()
				}
			}
		}
		return messaging.DefaultAuthorize(op)
	}
	backend := newBackend(t, cfg)
	ownerBroker, joinerBroker := backend.Broker, backend.Connect()
	defer open()
	owner := registered(t, ownerBroker, "owner")
	joiner := registered(t, joinerBroker, "joiner")
	id := channelCreate(t, owner, "review", messaging.ChannelOptions{})
	done := make(chan error, 1)
	go func() {
		_, err := joiner.Subscribe(t.Context(), "review", messaging.ChannelOptions{})
		done <- err
	}()
	await(t, entered)
	if err := owner.DeleteChannel(t.Context(), id, messaging.DeleteChannelOptions{}); err != nil {
		t.Fatal(err)
	}
	open()
	if err := doneError(t, done); !errors.Is(err, messaging.ErrUnknownChannel) {
		t.Fatalf("join after deletion: %v", err)
	}
	if queues, err := ownerBroker.Channels(t.Context()); err != nil || len(queues) != 0 || creationAttempted.Load() {
		t.Fatalf("join after deletion attempted creation: %v, queues=%+v, err=%v", creationAttempted.Load(), queues, err)
	}
}

func channelAuthorization(t *testing.T, newBackend Factory) {
	cfg := queueConfig()
	type action struct {
		agent, name string
		operation   messaging.Operation
	}
	calls := make(chan action, 10)
	rejected := make(chan messaging.Event, 4)
	cfg.Callbacks.OnEvent = func(ec messaging.EventContext) {
		if ec.Event.Kind == messaging.Rejected && ec.Event.Operation == messaging.CreateChannelOperation {
			rejected <- ec.Event
		}
	}
	cfg.Callbacks.Authorize = func(op messaging.OperationContext) error {
		switch op.Operation {
		case messaging.CreateChannelOperation, messaging.SubscribeOperation:
			calls <- action{op.AgentID, op.Channel.Name, op.Operation}
			if op.Channel.Name == "deny-create" && op.Operation == messaging.CreateChannelOperation ||
				op.Channel.Name == "deny-subscribe" && op.Operation == messaging.SubscribeOperation {
				return messaging.ErrDenied
			}
		}
		return messaging.DefaultAuthorize(op)
	}
	b := newBackend(t, cfg).Broker
	owner := registered(t, b, "owner")
	member := registered(t, b, "member")
	for _, name := range []string{"deny-create", "deny-subscribe"} {
		if id, err := owner.CreateChannel(t.Context(), name, messaging.ChannelOptions{}); id != "" || !errors.Is(err, messaging.ErrDenied) {
			t.Fatalf("denied creation of %q: %q %v", name, id, err)
		}
	}
	if _, err := owner.CreateChannel(t.Context(), "review", messaging.ChannelOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := member.Subscribe(t.Context(), "review", messaging.ChannelOptions{}); err != nil {
		t.Fatal(err)
	}
	if queues, err := b.Channels(t.Context()); err != nil || len(queues) != 1 || queues[0].Name != "review" || queues[0].Subscribers != 2 {
		t.Fatalf("channel state after authorization: %+v %v", queues, err)
	}
	want := []action{
		{"owner", "deny-create", messaging.CreateChannelOperation},
		{"owner", "deny-subscribe", messaging.CreateChannelOperation},
		{"owner", "deny-subscribe", messaging.SubscribeOperation},
		{"owner", "review", messaging.CreateChannelOperation},
		{"owner", "review", messaging.SubscribeOperation},
		{"member", "review", messaging.SubscribeOperation},
	}
	got := make([]action, 0, len(calls))
	for len(calls) != 0 {
		got = append(got, <-calls)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("authorization calls: %+v, want %+v", got, want)
	}
	if len(rejected) != 2 {
		t.Fatalf("got %d rejected creation events, want two", len(rejected))
	}
	for range 2 {
		if e := <-rejected; e.AgentID != owner.ID() || e.Queue == "" || !errors.Is(e.Err, messaging.ErrDenied) {
			t.Fatalf("rejected creation event: %+v", e)
		}
	}
}

func channelContract(t *testing.T, newBackend Factory) {
	b := newBackend(t, queueConfig()).Broker
	owner := registered(t, b, "owner")
	worker := registered(t, b, "worker")
	lead := registered(t, b, "lead")
	id := channelCreate(t, owner, "team", messaging.ChannelOptions{})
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
}

func channelDefaultsLimitsAndEcho(t *testing.T, newBackend Factory) {
	cfg := queueConfig()
	cfg.DefaultChannelUrgency = messaging.Urgent
	cfg.DefaultChannelEcho = true
	cfg.Limits.MaxChannels = 2
	b := newBackend(t, cfg).Broker
	a := registered(t, b, "a")
	other := registered(t, b, "other")
	defaults := channelCreate(t, a, "defaults", messaging.ChannelOptions{})
	no := false
	quiet := channelCreate(t, a, "quiet", messaging.ChannelOptions{Urgency: messaging.Normal, Echo: &no})
	if q := queueInfo(t, b, defaults); q.Urgency != messaging.Urgent || !q.Echo {
		t.Fatalf("configured defaults %+v", q)
	}
	if q := queueInfo(t, b, quiet); q.Urgency != messaging.Normal || q.Echo {
		t.Fatalf("creation overrides %+v", q)
	}
	if _, err := other.CreateChannel(t.Context(), "full", messaging.ChannelOptions{}); !errors.Is(err, messaging.ErrFull) {
		t.Fatal("channel limit:", err)
	}
	if r, err := a.Publish(t.Context(), quiet, messaging.Outgoing{Body: "no recipients"}); !errors.Is(err, messaging.ErrNoRecipients) || r != (messaging.Receipt{}) {
		t.Fatalf("no recipients %+v %v", r, err)
	}
	if joined := channelSubscribe(t, other, "quiet", messaging.ChannelOptions{}); joined != quiet {
		t.Fatalf("subscribe at channel limit joined %q, want %q", joined, quiet)
	}
	channelBodies(t, other)
	broadcast(t, a, quiet, "worker", 1)
	broadcast(t, a, defaults, "self", 1)
	if ms := channelBodies(t, a, "self"); ms[0].Urgency != messaging.Urgent {
		t.Fatal("channel default urgency not applied")
	}
	channelBodies(t, other, "worker")
}

func channelQuotaAtomicity(t *testing.T, newBackend Factory) {
	for _, bound := range []string{"inbox-count", "inbox-bytes", "global-count", "global-bytes", "empty-body"} {
		t.Run(bound, func(t *testing.T) {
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
			b := newBackend(t, cfg).Broker
			lead := registered(t, b, "lead")
			a := registered(t, b, "a")
			other := registered(t, b, "other")
			id := channelCreate(t, a, "team", messaging.ChannelOptions{})
			channelSubscribe(t, other, "team", messaging.ChannelOptions{})
			sent(t, lead, a.ID(), "xy", messaging.Normal)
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

func channelOwnershipPolicyAndByteIdentity(t *testing.T, newBackend Factory) {
	cfg := queueConfig()
	cfg.Callbacks.Authorize = func(op messaging.OperationContext) error {
		if op.Channel != nil {
			name := op.Channel.Name
			if op.Operation == messaging.CreateChannelOperation && name == "no-create" || op.Operation == messaging.SubscribeOperation && name == "no-subscribe" {
				return messaging.ErrDenied
			}
			if op.Operation == messaging.ListChannelsOperation && op.AgentID == "viewer" {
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
	b := newBackend(t, cfg).Broker
	ownerID := string([]byte{'o', 0xff, 0, 'r'})
	owner := registered(t, b, ownerID)
	viewer := registered(t, b, "viewer")
	id := channelCreate(t, owner, "visible", messaging.ChannelOptions{})
	channelCreate(t, owner, "hidden", messaging.ChannelOptions{})
	for _, name := range []string{"no-create", "no-subscribe"} {
		if _, err := owner.CreateChannel(t.Context(), name, messaging.ChannelOptions{}); !errors.Is(err, messaging.ErrDenied) {
			t.Fatal("denied creation", err)
		}
	}
	if q := queueInfo(t, b, id); q.OwnerID != ownerID || q.Name != "visible" {
		t.Fatalf("owner bytes / immutable metadata %+v", q)
	}
	if qs, err := viewer.Channels(t.Context()); err != nil || len(qs) != 1 || qs[0].ID != id {
		t.Fatalf("discovery %+v %v", qs, err)
	}
	if err := viewer.DeleteChannel(t.Context(), id, messaging.DeleteChannelOptions{}); !errors.Is(err, messaging.ErrDenied) {
		t.Fatal("nonowner deletion", err)
	}
	channelCreate(t, owner, "broken", messaging.ChannelOptions{})
	if _, err := viewer.Channels(t.Context()); !errors.Is(err, messaging.ErrInvalidArgument) {
		t.Fatal("discovery non-denial error", err)
	}
	if err := b.Unregister(t.Context(), ownerID); err != nil {
		t.Fatal(err)
	}
	fresh := registered(t, b, ownerID)
	if q := queueInfo(t, b, id); q.Subscribers != 0 || q.OwnerID != ownerID {
		t.Fatalf("orphan %+v", q)
	}
	if err := fresh.DeleteChannel(t.Context(), id, messaging.DeleteChannelOptions{}); !errors.Is(err, messaging.ErrDenied) {
		t.Fatal("reused identity took ownership", err)
	}
	if err := b.DeleteChannel(t.Context(), id, messaging.DeleteChannelOptions{}); err != nil {
		t.Fatal("host administration", err)
	}
	replacement := channelCreate(t, fresh, "visible", messaging.ChannelOptions{})
	if replacement == id {
		t.Fatal("deleted queue ID reused")
	}
	if _, err := fresh.Publish(t.Context(), id, messaging.Outgoing{}); !errors.Is(err, messaging.ErrUnknownChannel) {
		t.Fatal("stale destination", err)
	}
	for _, remove := range []func() error{func() error { return fresh.Unsubscribe(t.Context(), fresh.Inbox()) }, func() error {
		return b.DeleteChannel(t.Context(), fresh.Inbox(), messaging.DeleteChannelOptions{Discard: true})
	}} {
		if err := remove(); err == nil {
			t.Fatal("channel API deleted inbox")
		}
	}
}

func concurrentChannelSettingsChooseOneWinner(t *testing.T, newBackend Factory) {
	entered := make(chan struct{}, 2)
	release, open := unblock(t)
	cfg := queueConfig()
	cfg.Callbacks.Authorize = func(op messaging.OperationContext) error {
		if op.Operation == messaging.CreateChannelOperation {
			entered <- struct{}{}
			select {
			case <-release:
			case <-op.Done():
				return op.Err()
			}
		}
		return messaging.DefaultAuthorize(op)
	}
	backend := newBackend(t, cfg)
	b, other := backend.Broker, backend.Connect()
	agents := []messaging.Agent{registered(t, b, "urgent"), registered(t, other, "normal")}
	defer open()
	type outcome struct {
		id  messaging.QueueID
		err error
	}
	results := make(chan outcome, 2)
	for i, a := range agents {
		go func() {
			id, err := a.CreateChannel(t.Context(), "team", messaging.ChannelOptions{Urgency: []messaging.Urgency{messaging.Urgent, messaging.Normal}[i]})
			results <- outcome{id, err}
		}()
	}
	await(t, entered)
	await(t, entered)
	open()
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
			t.Fatal("concurrent creation stuck")
		}
	}
	if good == "" || conflicts != 1 || queueInfo(t, b, good).Subscribers != 1 {
		t.Fatal("conflicting creation changed membership")
	}
	q := queueInfo(t, b, good)
	wantUrgency := map[string]messaging.Urgency{"urgent": messaging.Urgent, "normal": messaging.Normal}
	if wantUrgency[q.OwnerID] != q.Urgency {
		t.Fatalf("winner's settings lost %+v", q)
	}
}

func channelDeleteFenceAndFIFOContract(t *testing.T, newBackend Factory) {
	closing, observe := channelEvents(messaging.ChannelClosing)
	cfg := queueConfig()
	cfg.Callbacks.OnEvent = observe
	b := newBackend(t, cfg).Broker
	lead := registered(t, b, "lead")
	saving := registered(t, b, "saving")
	reader := registered(t, b, "reader")
	id := channelCreate(t, saving, "team", messaging.ChannelOptions{Urgency: messaging.Urgent})
	channelSubscribe(t, reader, "team", messaging.ChannelOptions{})
	sent(t, lead, reader.ID(), "before", messaging.Urgent)
	broadcast(t, lead, id, "channel", 2)
	sent(t, lead, reader.ID(), "after", messaging.Urgent)
	sent(t, lead, reader.ID(), "normal", messaging.Normal)
	saved, release := holdChannelSave(t, saving, readOptions(), nil)
	deleted := make(chan error, 1)
	go func() { deleted <- b.DeleteChannel(t.Context(), id, messaging.DeleteChannelOptions{Discard: true}) }()
	await(t, closing)
	if !queueInfo(t, b, id).Closing {
		t.Fatal("delete did not fence")
	}
	channelBodies(t, reader, "before", "channel", "after", "normal")
	if _, err := lead.Publish(t.Context(), id, messaging.Outgoing{Body: "late"}); !errors.Is(err, messaging.ErrChannelClosing) {
		t.Fatal("publish closing", err)
	}
	if _, err := lead.Subscribe(t.Context(), "team", messaging.ChannelOptions{}); !errors.Is(err, messaging.ErrChannelClosing) {
		t.Fatal("subscribe closing", err)
	}
	if err := reader.Unsubscribe(t.Context(), id); !errors.Is(err, messaging.ErrChannelClosing) {
		t.Fatal("unsubscribe closing", err)
	}
	if err := b.DeleteChannel(t.Context(), id, messaging.DeleteChannelOptions{Discard: true}); !errors.Is(err, messaging.ErrChannelClosing) {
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
	if _, err := lead.Publish(t.Context(), id, messaging.Outgoing{Body: "deleted"}); !errors.Is(err, messaging.ErrUnknownChannel) {
		t.Fatal("publish after waited delete", err)
	}
}

func channelDeleteRollbackContract(t *testing.T, newBackend Factory) {
	// A save held across the rolled-back delete either fails, retaining its batch,
	// or commits. The not-empty rollback requires the save to fail first.
	for _, tc := range []struct {
		reason    string
		saveFails bool
	}{
		{"cancel", true},
		{"cancel", false},
		{"owner-unregister", true},
		{"owner-unregister", false},
		{"not-empty", true},
	} {
		reason := tc.reason
		t.Run(fmt.Sprintf("%s/saveFails=%t", reason, tc.saveFails), func(t *testing.T) {
			closing, observe := channelEvents(messaging.ChannelClosing)
			reopened, observeReopen := channelEvents(messaging.ChannelReopened)
			cfg := queueConfig()
			cfg.Callbacks.OnEvent = func(ec messaging.EventContext) { observe(ec); observeReopen(ec) }
			b := newBackend(t, cfg).Broker
			owner := registered(t, b, "owner")
			saving := registered(t, b, "saving")
			reader := registered(t, b, "reader")
			id := channelCreate(t, owner, "team", messaging.ChannelOptions{})
			channelSubscribe(t, saving, "team", messaging.ChannelOptions{})
			channelSubscribe(t, reader, "team", messaging.ChannelOptions{})
			broadcast(t, owner, id, "retained", 2)
			var saveFailure error
			if tc.saveFails {
				saveFailure = errors.New("failed save")
			}
			saved, release := holdChannelSave(t, saving, readOptions(), saveFailure)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- owner.DeleteChannel(ctx, id, messaging.DeleteChannelOptions{}) }()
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
				err := doneError(t, saved)
				if tc.saveFails && !errors.Is(err, saveFailure) || !tc.saveFails && err != nil {
					t.Fatalf("save across rolled-back delete: %v", err)
				}
				if !tc.saveFails {
					channelBodies(t, saving)
				}
			}
			if _, err := reader.Publish(t.Context(), id, messaging.Outgoing{Body: "available"}); err != nil {
				t.Fatal("failed delete did not restore publication:", err)
			}
		})
	}
}

func channelUnsubscribeReservationContract(t *testing.T, newBackend Factory) {
	for _, affected := range []bool{false, true} {
		t.Run(fmt.Sprintf("affected=%t", affected), func(t *testing.T) {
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
			b := newBackend(t, cfg).Broker
			lead := registered(t, b, "lead")
			a := registered(t, b, "a")
			id := channelCreate(t, a, "team", messaging.ChannelOptions{})
			if !affected {
				sent(t, lead, a.ID(), "reserved direct", messaging.Normal)
			}
			broadcast(t, lead, id, "channel", 1)
			sent(t, lead, a.ID(), "after", messaging.Normal)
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

func immediateUnreadDeleteReopensChannel(t *testing.T, newBackend Factory) {
	b := newBackend(t, queueConfig()).Broker
	owner := registered(t, b, "owner")
	reader := registered(t, b, "reader")
	id := channelCreate(t, owner, "team", messaging.ChannelOptions{})
	channelSubscribe(t, reader, "team", messaging.ChannelOptions{})
	broadcast(t, owner, id, "retained", 1)
	if err := owner.DeleteChannel(t.Context(), id, messaging.DeleteChannelOptions{}); !errors.Is(err, messaging.ErrNotEmpty) {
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
	if err := owner.DeleteChannel(t.Context(), id, messaging.DeleteChannelOptions{}); err != nil {
		t.Fatal("empty delete after rollback", err)
	}
}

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

// holdChannelSave blocks a real save callback until release. Its cleanup
// releases and joins the save, including after assertion failures.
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
