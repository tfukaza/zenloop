package embedded_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/messaging/embedded"
)

func config() messaging.Config {
	return messaging.Config{Limits: messaging.Limits{MaxAgents: 8, MaxChannels: 32, MaxPendingMessages: 128, MaxPendingBytes: 1 << 20,
		MaxInboxMessages: 64, MaxInboxBytes: 1 << 19, MaxMessageBytes: 1 << 16}}
}

func options() messaging.ReadOptions {
	return messaging.ReadOptions{MaxMessages: 64, MaxBytes: 1 << 20}
}

func gate(t *testing.T) (<-chan struct{}, func()) {
	t.Helper()
	c := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(c) }) }
	t.Cleanup(release)
	return c, release
}

func asynchronous(t *testing.T, parent context.Context, fn func(context.Context) error) (<-chan error, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(parent)
	done, joined := make(chan error, 1), make(chan struct{})
	go func() { defer close(joined); done <- fn(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-joined:
		case <-time.After(time.Second):
			t.Error("operation cleanup did not finish")
		}
	})
	return done, cancel
}

func result(t *testing.T, ctx context.Context, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		t.Fatal("operation did not finish:", ctx.Err())
		return ctx.Err()
	}
}

func setup(t *testing.T, cfg messaging.Config) (messaging.Broker, context.Context) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	b, err := embedded.New(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		cleanup, stop := context.WithTimeout(context.Background(), time.Second)
		defer stop()
		if err := b.Close(cleanup); err != nil {
			t.Error(err)
		}
	})
	return b, ctx
}

func register(t *testing.T, ctx context.Context, b messaging.Broker, id string) messaging.Agent {
	t.Helper()
	a, err := b.Register(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if a.ID() != id || a.Inbox() == "" {
		t.Fatalf("invalid registration: %q %q", a.ID(), a.Inbox())
	}
	return a
}

func publish(t *testing.T, ctx context.Context, sender, receiver messaging.Agent, body string, urgency messaging.Urgency) messaging.Receipt {
	t.Helper()
	r, err := sender.Publish(ctx, receiver.Inbox(), messaging.Outgoing{Body: body, Urgency: urgency})
	if err != nil {
		t.Fatal(err)
	}
	if r.MessageID == "" || r.Queue != receiver.Inbox() {
		t.Fatalf("invalid receipt: %+v", r)
	}
	return r
}

func inspect(t *testing.T, ctx context.Context, a messaging.Agent, bodies ...string) []messaging.Message {
	t.Helper()
	ms, err := a.Peek(ctx, options())
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(ms))
	for _, m := range ms {
		got = append(got, m.Body)
		if m.ID == "" || m.Queue != a.Inbox() {
			t.Fatalf("invalid message: %+v", m)
		}
	}
	if !reflect.DeepEqual(got, append([]string{}, bodies...)) {
		t.Fatalf("bodies %v, want %v", got, bodies)
	}
	return ms
}

func TestRegistrationAndConfig(t *testing.T) {
	if err := messaging.DefaultAuthorize(messaging.OperationContext{}); !errors.Is(err, messaging.ErrInvalidArgument) {
		t.Fatal(err)
	}
	if _, err := embedded.New(nil, config()); !errors.Is(err, messaging.ErrInvalidArgument) {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := embedded.New(canceled, config()); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*messaging.Limits){
		"agents":      func(l *messaging.Limits) { l.MaxAgents = 0 },
		"channels":    func(l *messaging.Limits) { l.MaxChannels = 0 },
		"count":       func(l *messaging.Limits) { l.MaxPendingMessages = -1 },
		"bytes":       func(l *messaging.Limits) { l.MaxPendingBytes = 0 },
		"inbox-count": func(l *messaging.Limits) { l.MaxInboxMessages = 0 },
		"inbox-bytes": func(l *messaging.Limits) { l.MaxInboxBytes = -1 },
		"body":        func(l *messaging.Limits) { l.MaxMessageBytes = 0 },
	} {
		t.Run(name, func(t *testing.T) {
			cfg := config()
			mutate(&cfg.Limits)
			if _, err := embedded.New(t.Context(), cfg); !errors.Is(err, messaging.ErrInvalidArgument) {
				t.Fatal(err)
			}
		})
	}
	for name, mutate := range map[string]func(*messaging.Config){
		"direct-default":  func(c *messaging.Config) { c.DefaultUrgency = 99 },
		"channel-default": func(c *messaging.Config) { c.DefaultChannelUrgency = 99 },
	} {
		t.Run(name, func(t *testing.T) {
			cfg := config()
			mutate(&cfg)
			if _, err := embedded.New(t.Context(), cfg); !errors.Is(err, messaging.ErrInvalidArgument) {
				t.Fatal(err)
			}
		})
	}
	cfg := config()
	cfg.Limits.MaxAgents = 2
	b, ctx := setup(t, cfg)
	cfg.Limits.MaxAgents = 1
	cfg.Callbacks.Authorize = func(messaging.OperationContext) error { return errors.New("changed") }
	a := register(t, ctx, b, "a")
	register(t, ctx, b, "b")
	for _, id := range []string{"", strings.Repeat("x", 129)} {
		if _, err := b.Register(ctx, id); !errors.Is(err, messaging.ErrInvalidArgument) {
			t.Fatal(err)
		}
	}
	if _, err := b.Register(ctx, "a"); !errors.Is(err, messaging.ErrDuplicateAgent) {
		t.Fatal(err)
	}
	if _, err := b.Register(ctx, "c"); !errors.Is(err, messaging.ErrFull) {
		t.Fatal(err)
	}
	if err := b.Unregister(ctx, "b"); err != nil {
		t.Fatal(err)
	}
	register(t, ctx, b, "c")
	publish(t, ctx, a, a, "snapshot", messaging.Unspecified)
	inspect(t, ctx, a, "snapshot")
}

func TestOrderingAndReadBudgets(t *testing.T) {
	b, ctx := setup(t, config())
	lead := register(t, ctx, b, "lead")
	a := register(t, ctx, b, "reviewer")
	var receipts []messaging.Receipt
	for _, x := range []struct {
		body    string
		urgency messaging.Urgency
	}{{"A", messaging.Normal}, {"BB", messaging.Urgent}, {"CCC", messaging.Urgent}, {"D", messaging.Unspecified}} {
		receipts = append(receipts, publish(t, ctx, lead, a, x.body, x.urgency))
	}
	ms := inspect(t, ctx, a, "BB", "CCC", "D", "A")
	seen := map[messaging.MessageID]bool{}
	for _, m := range ms {
		if m.From != "lead" || seen[m.ID] {
			t.Fatalf("identity: %+v", m)
		}
		seen[m.ID] = true
	}
	for _, r := range receipts {
		if !seen[r.MessageID] {
			t.Fatalf("missing receipt %v", r)
		}
	}
	ms[0].Body = "changed"
	inspect(t, ctx, a, "BB", "CCC", "D", "A")
	opts := messaging.ReadOptions{MaxMessages: 2, MaxBytes: 4, Wait: true}
	ms, err := a.Peek(ctx, opts)
	if err != nil || len(ms) != 1 || ms[0].Body != "BB" {
		t.Fatalf("prefix: %v %v", ms, err)
	}
	opts.MaxBytes = 1
	if _, err = a.Peek(ctx, opts); !errors.Is(err, messaging.ErrBatchTooSmall) {
		t.Fatal(err)
	}
	if _, err = a.Consume(ctx, opts, func(context.Context, []messaging.Message) error { t.Error("undersized handler invoked"); return nil }); !errors.Is(err, messaging.ErrBatchTooSmall) {
		t.Fatal(err)
	}
	opts = options()
	opts.UrgentOnly = true
	count, err := a.Consume(ctx, opts, func(_ context.Context, batch []messaging.Message) error {
		if len(batch) != 3 {
			return fmt.Errorf("urgent count %d", len(batch))
		}
		return nil
	})
	if err != nil || count != 3 {
		t.Fatalf("consume: %d %v", count, err)
	}
	inspect(t, ctx, a, "A")
	opts.Wait = false
	if n, err := a.Consume(ctx, opts, func(context.Context, []messaging.Message) error { t.Error("no urgent messages"); return nil }); err != nil || n != 0 {
		t.Fatalf("empty urgent %d %v", n, err)
	}
	for _, opts := range []messaging.ReadOptions{{MaxMessages: 1}, {MaxBytes: 1}} {
		if _, err := a.Peek(ctx, opts); !errors.Is(err, messaging.ErrInvalidArgument) {
			t.Fatal(err)
		}
	}
	if _, err := a.Consume(ctx, options(), nil); !errors.Is(err, messaging.ErrInvalidArgument) {
		t.Fatal(err)
	}
}

func TestSaveOutcomeAndSnapshots(t *testing.T) {
	b, ctx := setup(t, config())
	a := register(t, ctx, b, "a")
	publish(t, ctx, a, a, "original", messaging.Unspecified)
	saveError := errors.New("save failed")
	count, err := a.Consume(ctx, options(), func(_ context.Context, batch []messaging.Message) error {
		batch[0] = messaging.Message{Body: "mutated"}
		return saveError
	})
	if count != 0 || !errors.Is(err, saveError) {
		t.Fatalf("save outcome %d %v", count, err)
	}
	inspect(t, ctx, a, "original")
	func() {
		defer func() {
			if recover() != "save panic" {
				t.Error("handler panic was not propagated")
			}
		}()
		_, _ = a.Consume(ctx, options(), func(context.Context, []messaging.Message) error { panic("save panic") })
	}()
	inspect(t, ctx, a, "original")
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err = a.Consume(canceled, options(), func(context.Context, []messaging.Message) error { t.Error("precanceled handler"); return nil }); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	callCtx, stop := context.WithCancel(ctx)
	defer stop()
	count, err = a.Consume(callCtx, options(), func(context.Context, []messaging.Message) error { stop(); return nil })
	if err != nil || count != 1 {
		t.Fatalf("saved after cancel %d %v", count, err)
	}
	inspect(t, ctx, a)
}

func TestIndependentCapacityLimits(t *testing.T) {
	for _, kind := range []string{"global-count", "inbox-count", "global-bytes", "inbox-bytes", "message"} {
		t.Run(kind, func(t *testing.T) {
			cfg := config()
			switch kind {
			case "global-count":
				cfg.Limits.MaxPendingMessages = 1
			case "inbox-count":
				cfg.Limits.MaxInboxMessages = 1
			case "global-bytes":
				cfg.Limits.MaxPendingBytes = 6
			case "inbox-bytes":
				cfg.Limits.MaxInboxBytes = 6
			case "message":
				cfg.Limits.MaxMessageBytes = 3
			}
			b, ctx := setup(t, cfg)
			a := register(t, ctx, b, "a")
			other := register(t, ctx, b, "other")
			if kind == "message" {
				if _, err := a.Publish(ctx, a.Inbox(), messaging.Outgoing{Body: "1234"}); !errors.Is(err, messaging.ErrTooLarge) {
					t.Fatal(err)
				}
				inspect(t, ctx, a)
				return
			}
			publish(t, ctx, a, a, "1234", messaging.Unspecified)
			target := a
			if strings.HasPrefix(kind, "global") {
				target = other
			}
			if _, err := a.Publish(ctx, target.Inbox(), messaging.Outgoing{Body: "123"}); !errors.Is(err, messaging.ErrFull) {
				t.Fatalf("limit %s: %v", kind, err)
			}
			if _, err := a.Consume(ctx, options(), func(context.Context, []messaging.Message) error { return nil }); err != nil {
				t.Fatal(err)
			}
			publish(t, ctx, a, target, "123", messaging.Unspecified)
			if err := b.Unregister(ctx, target.ID()); err != nil {
				t.Fatal(err)
			}
			fresh := register(t, ctx, b, "fresh")
			publish(t, ctx, fresh, fresh, "1234", messaging.Unspecified)
		})
	}
}

func TestReservedBatchAndConcurrentPublish(t *testing.T) {
	cfg := config()
	cfg.Limits.MaxInboxMessages = 2
	b, ctx := setup(t, cfg)
	a := register(t, ctx, b, "a")
	publish(t, ctx, a, a, "A", messaging.Unspecified)
	entered, release, finished := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	callCtx, cancel := context.WithCancel(ctx)
	joined := make(chan struct{})
	go func() {
		defer close(joined)
		_, err := a.Consume(callCtx, options(), func(c context.Context, batch []messaging.Message) error {
			close(entered)
			select {
			case <-release:
				return nil
			case <-c.Done():
				return c.Err()
			}
		})
		finished <- err
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-joined:
		case <-time.After(time.Second):
			t.Error("consumer cleanup did not finish")
		}
	})
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	inspect(t, ctx, a, "A")
	publish(t, ctx, a, a, "B", messaging.Normal)
	if _, err := a.Publish(ctx, a.Inbox(), messaging.Outgoing{Body: "C"}); !errors.Is(err, messaging.ErrFull) {
		t.Fatal(err)
	}
	if _, err := a.Consume(ctx, options(), func(context.Context, []messaging.Message) error { return nil }); !errors.Is(err, messaging.ErrBusy) {
		t.Fatal(err)
	}
	if err := b.Unregister(ctx, "a"); !errors.Is(err, messaging.ErrBusy) {
		t.Fatal(err)
	}
	close(release)
	select {
	case err := <-finished:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	inspect(t, ctx, a, "B")
}

func TestWaitAndClose(t *testing.T) {
	b, ctx := setup(t, config())
	a := register(t, ctx, b, "a")
	opts := options()
	opts.Wait = true
	for i := range 20 {
		done := make(chan error, 1)
		go func() {
			_, err := a.Consume(ctx, opts, func(_ context.Context, batch []messaging.Message) error {
				if len(batch) != 1 || batch[0].Body != fmt.Sprint(i) {
					return fmt.Errorf("unexpected batch %+v", batch)
				}
				return nil
			})
			done <- err
		}()
		publish(t, ctx, a, a, fmt.Sprint(i), messaging.Unspecified)
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal("lost wakeup")
		}
	}
	callCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		_, err := a.Consume(callCtx, opts, func(context.Context, []messaging.Message) error { return errors.New("unexpected handler") })
		done <- err
	}()
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := b.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err := b.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Register(ctx, "closed"); !errors.Is(err, messaging.ErrClosed) {
		t.Fatal(err)
	}
	if _, err := a.Peek(ctx, options()); !errors.Is(err, messaging.ErrClosed) {
		t.Fatal(err)
	}
}

func TestPriorityArrivalsDuringSave(t *testing.T) {
	b, ctx := setup(t, config())
	a := register(t, ctx, b, "a")
	publish(t, ctx, a, a, "normal", messaging.Normal)
	entered := make(chan struct{})
	release, open := gate(t)
	defer open()
	done, _ := asynchronous(t, ctx, func(c context.Context) error {
		_, err := a.Consume(c, options(), func(c context.Context, batch []messaging.Message) error {
			if len(batch) != 1 || batch[0].Body != "normal" {
				return fmt.Errorf("wrong reservation: %+v", batch)
			}
			close(entered)
			select {
			case <-release:
				return nil
			case <-c.Done():
				return c.Err()
			}
		})
		return err
	})
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	publish(t, ctx, a, a, "urgent", messaging.Urgent)
	open()
	if err := result(t, ctx, done); err != nil {
		t.Fatal(err)
	}
	inspect(t, ctx, a, "urgent")
}

func TestUrgentOnlyWaitsPastNormal(t *testing.T) {
	b, ctx := setup(t, config())
	a := register(t, ctx, b, "a")
	publish(t, ctx, a, a, "normal", messaging.Normal)
	opts := options()
	opts.Wait = true
	opts.UrgentOnly = true
	deadline, cancel := context.WithTimeout(ctx, 10*time.Millisecond)
	n, err := a.Consume(deadline, opts, func(context.Context, []messaging.Message) error {
		t.Error("normal message reached urgent-only handler")
		return nil
	})
	cancel()
	if n != 0 || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("normal-only wait returned %d, %v", n, err)
	}
	inspect(t, ctx, a, "normal")
	done, _ := asynchronous(t, ctx, func(c context.Context) error {
		_, err := a.Consume(c, opts, func(_ context.Context, batch []messaging.Message) error {
			if len(batch) != 1 || batch[0].Body != "urgent" {
				return fmt.Errorf("wrong urgent batch %+v", batch)
			}
			return nil
		})
		return err
	})
	publish(t, ctx, a, a, "urgent", messaging.Urgent)
	if err := result(t, ctx, done); err != nil {
		t.Fatal(err)
	}
	inspect(t, ctx, a, "normal")
}

func TestSuccessfulReadPrefixes(t *testing.T) {
	for _, limit := range []string{"count", "bytes"} {
		t.Run(limit, func(t *testing.T) {
			b, ctx := setup(t, config())
			a := register(t, ctx, b, "a")
			publish(t, ctx, a, a, "AA", messaging.Urgent)
			publish(t, ctx, a, a, "BBB", messaging.Urgent)
			publish(t, ctx, a, a, "C", messaging.Normal)
			opts := options()
			opts.MaxMessages = 2
			want := []string{"AA", "BBB"}
			remaining := []string{"C"}
			if limit == "bytes" {
				opts.MaxMessages = 64
				opts.MaxBytes = 4
				want = []string{"AA"}
				remaining = []string{"BBB", "C"}
			}
			ms, err := a.Peek(ctx, opts)
			if err != nil || len(ms) != len(want) {
				t.Fatalf("prefix peek: %v %v", ms, err)
			}
			for i, body := range want {
				if ms[i].Body != body {
					t.Fatalf("prefix %v", ms)
				}
			}
			n, err := a.Consume(ctx, opts, func(_ context.Context, batch []messaging.Message) error {
				if len(batch) != len(want) {
					return fmt.Errorf("batch length %d", len(batch))
				}
				for i, body := range want {
					if batch[i].Body != body {
						return fmt.Errorf("batch %v", batch)
					}
				}
				return nil
			})
			if err != nil || n != len(want) {
				t.Fatalf("prefix consume: %d %v", n, err)
			}
			inspect(t, ctx, a, remaining...)
		})
	}
}

func TestDefaultUrgencySnapshot(t *testing.T) {
	cfg := config()
	cfg.DefaultUrgency = messaging.Normal
	b, ctx := setup(t, cfg)
	cfg.DefaultUrgency = messaging.Urgent
	a := register(t, ctx, b, "a")
	publish(t, ctx, a, a, "default", messaging.Unspecified)
	ms := inspect(t, ctx, a, "default")
	if ms[0].Urgency != messaging.Normal {
		t.Fatal(ms[0].Urgency)
	}
}

func TestCallbacks(t *testing.T) {
	denied, transformed := errors.New("policy denial"), errors.New("transform failure")
	beforeCalls := 0
	var events []messaging.Event
	cfg := config()
	cfg.Limits.MaxMessageBytes = 20
	cfg.Callbacks.Authorize = func(op messaging.OperationContext) error {
		if err := messaging.DefaultAuthorize(op); err != nil {
			return err
		}
		if op.AgentID == "denied" {
			return denied
		}
		return nil
	}
	cfg.Callbacks.PreparePublish = func(pc messaging.PublishContext) (messaging.Outgoing, error) {
		beforeCalls++
		switch pc.Outgoing.Body {
		case "fail":
			return messaging.Outgoing{}, transformed
		case "large":
			return messaging.Outgoing{Body: strings.Repeat("x", 21)}, nil
		case "invalid":
			return messaging.Outgoing{Urgency: 99}, nil
		}
		pc.AgentID = "forged"
		pc.Queue = "forged"
		return messaging.Outgoing{Body: "transformed", Urgency: messaging.Normal}, nil
	}
	cfg.Callbacks.OnEvent = func(ec messaging.EventContext) {
		if ec.Event.Kind != messaging.Closed {
			events = append(events, ec.Event)
		}
	}
	b, ctx := setup(t, cfg)
	a := register(t, ctx, b, "allowed")
	blocked := register(t, ctx, b, "denied")
	if _, err := blocked.Publish(ctx, a.Inbox(), messaging.Outgoing{}); !errors.Is(err, denied) {
		t.Fatal(err)
	}
	if beforeCalls != 0 {
		t.Fatal("unauthorized transformation ran")
	}
	if _, err := blocked.Peek(ctx, options()); !errors.Is(err, denied) {
		t.Fatal(err)
	}
	if _, err := blocked.Consume(ctx, options(), func(context.Context, []messaging.Message) error { t.Error("denied handler"); return nil }); !errors.Is(err, denied) {
		t.Fatal(err)
	}
	publish(t, ctx, a, a, "raw", messaging.Urgent)
	ms := inspect(t, ctx, a, "transformed")
	if ms[0].From != "allowed" || ms[0].Urgency != messaging.Normal {
		t.Fatalf("forged message: %+v", ms[0])
	}
	for body, want := range map[string]error{"fail": transformed, "large": messaging.ErrTooLarge, "invalid": messaging.ErrInvalidArgument} {
		if _, err := a.Publish(ctx, a.Inbox(), messaging.Outgoing{Body: body}); !errors.Is(err, want) {
			t.Fatalf("%s: %v", body, err)
		}
		if !errors.Is(events[len(events)-1].Err, want) {
			t.Fatalf("event error: %v", events[len(events)-1].Err)
		}
	}
	inspect(t, ctx, a, "transformed")
	if err := b.Close(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestIdentityRevalidation(t *testing.T) {
	for _, replaced := range []string{"sender", "recipient"} {
		t.Run(replaced, func(t *testing.T) {
			entered := make(chan struct{})
			release, open := gate(t)
			defer open()
			cfg := config()
			outcomes := make(chan messaging.PublishResultContext, 2)
			cfg.Callbacks.AfterPublish = func(c messaging.PublishResultContext) { outcomes <- c }
			cfg.Callbacks.PreparePublish = func(pc messaging.PublishContext) (messaging.Outgoing, error) {
				if pc.Outgoing.Body == "held" {
					close(entered)
					select {
					case <-release:
					case <-pc.Done():
						return messaging.Outgoing{}, pc.Err()
					}
				}
				return pc.Outgoing, nil
			}
			b, ctx := setup(t, cfg)
			sender := register(t, ctx, b, "sender")
			recipient := register(t, ctx, b, "recipient")
			done, _ := asynchronous(t, ctx, func(c context.Context) error {
				_, err := sender.Publish(c, recipient.Inbox(), messaging.Outgoing{Body: "held"})
				return err
			})
			select {
			case <-entered:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			unregistered, _ := asynchronous(t, ctx, func(c context.Context) error { return b.Unregister(c, replaced) })
			if err := result(t, ctx, unregistered); err != nil {
				t.Fatal(err)
			}
			fresh := register(t, ctx, b, replaced)
			open()
			want := messaging.ErrUnregistered
			if replaced == "recipient" {
				want = messaging.ErrUnknownQueue
			}
			if err := result(t, ctx, done); !errors.Is(err, want) {
				t.Fatal(err)
			}
			select {
			case got := <-outcomes:
				if !errors.Is(got.Err, want) || got.Receipt != (messaging.Receipt{}) || got.Outgoing.Body != "held" {
					t.Fatalf("stale publication outcome: %+v", got)
				}
			default:
				t.Fatal("missing publication outcome")
			}
			if len(outcomes) != 0 {
				t.Fatal("duplicate publication outcome")
			}
			inspect(t, ctx, fresh)
			if replaced == "sender" {
				if _, err := sender.Peek(ctx, options()); !errors.Is(err, messaging.ErrUnregistered) {
					t.Fatal(err)
				}
				inspect(t, ctx, recipient)
			} else {
				if recipient.Inbox() == fresh.Inbox() {
					t.Fatal("inbox identity reused")
				}
				if _, err := recipient.Peek(ctx, options()); !errors.Is(err, messaging.ErrUnregistered) {
					t.Fatal(err)
				}
				if _, err := sender.Publish(ctx, recipient.Inbox(), messaging.Outgoing{}); !errors.Is(err, messaging.ErrUnknownQueue) {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestShutdownJoinsCallbacks(t *testing.T) {
	entered, canceled, closed := make(chan struct{}), make(chan struct{}), make(chan struct{})
	release, open := gate(t)
	defer open()
	releaseClosed, openClosed := gate(t)
	defer openClosed()
	ownerCtx, ownerCancel := context.WithCancel(t.Context())
	defer ownerCancel()
	cfg := config()
	cfg.Callbacks.AfterPublish = func(c messaging.PublishResultContext) {
		if c.Err != nil || c.Receipt.MessageID == "" {
			t.Errorf("after commit: %+v", c)
		}
		close(entered)
		<-c.Done()
		close(canceled)
		<-release
	}
	cfg.Callbacks.OnEvent = func(ec messaging.EventContext) {
		if ec.Event.Kind == messaging.Closed {
			close(closed)
			<-releaseClosed
		}
	}
	b, err := embedded.New(ownerCtx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ownerCancel()
		c, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := b.Close(c); err != nil {
			t.Error(err)
		}
	})
	a := register(t, t.Context(), b, "a")
	done, _ := asynchronous(t, t.Context(), func(c context.Context) error {
		_, err := a.Publish(c, a.Inbox(), messaging.Outgoing{Body: "saved"})
		return err
	})
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("observer not entered")
	}
	ownerCancel()
	select {
	case <-canceled:
	case <-time.After(time.Second):
		t.Fatal("backend cancellation did not reach observer")
	}
	if _, err := b.Register(t.Context(), "late"); !errors.Is(err, messaging.ErrClosed) {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	if err := b.Close(short); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	cancel()
	open()
	if err := result(t, t.Context(), done); err != nil {
		t.Fatal("observer cancellation undid committed publication:", err)
	}
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("closed observer not called")
	}
	short, cancel = context.WithTimeout(t.Context(), 10*time.Millisecond)
	if err := b.Close(short); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("close did not join observer:", err)
	}
	cancel()
	openClosed()
	if err := b.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestShutdownRejectsPendingPublication(t *testing.T) {
	entered := make(chan struct{})
	cfg := config()
	cfg.Callbacks.PreparePublish = func(pc messaging.PublishContext) (messaging.Outgoing, error) {
		close(entered)
		<-pc.Done()
		return pc.Outgoing, nil
	}
	b, ctx := setup(t, cfg)
	a := register(t, ctx, b, "a")
	done, _ := asynchronous(t, ctx, func(c context.Context) error {
		_, err := a.Publish(c, a.Inbox(), messaging.Outgoing{Body: "not saved"})
		return err
	})
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := b.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err := result(t, ctx, done); !errors.Is(err, messaging.ErrClosed) {
		t.Fatal(err)
	}
}

func TestConcurrentPublishers(t *testing.T) {
	b, ctx := setup(t, config())
	receiver := register(t, ctx, b, "receiver")
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for p := range 4 {
		sender := register(t, ctx, b, fmt.Sprint(p))
		wg.Go(func() {
			for i := range 12 {
				if _, err := sender.Publish(ctx, receiver.Inbox(), messaging.Outgoing{Body: fmt.Sprintf("%d:%d", p, i)}); err != nil {
					errs <- err
					return
				}
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	ms, err := receiver.Peek(ctx, options())
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) != 48 {
		t.Fatal("publication count:", len(ms))
	}
	next := make([]int, 4)
	seen := map[messaging.MessageID]bool{}
	for _, m := range ms {
		var p, i int
		if _, err := fmt.Sscanf(m.Body, "%d:%d", &p, &i); err != nil || p < 0 || p >= 4 || i != next[p] || seen[m.ID] {
			t.Fatalf("message order/identity: %+v %v", m, next)
		}
		next[p]++
		seen[m.ID] = true
	}
	count, err := receiver.Consume(ctx, options(), func(context.Context, []messaging.Message) error { return nil })
	if err != nil || count != 48 {
		t.Fatalf("drain %d %v", count, err)
	}
	inspect(t, ctx, receiver)
}
