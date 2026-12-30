package embedded_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/messaging/embedded"
	"github.com/tfukaza/zenloop/sdk/messaging/messagingtest"
	"github.com/tfukaza/zenloop/sdk/wordid"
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
	r, err := sender.Send(ctx, receiver.ID(), messaging.Outgoing{Body: body, Urgency: urgency})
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
				if _, err := a.Send(ctx, a.ID(), messaging.Outgoing{Body: "1234"}); !errors.Is(err, messaging.ErrTooLarge) {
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
			if _, err := a.Send(ctx, target.ID(), messaging.Outgoing{Body: "123"}); !errors.Is(err, messaging.ErrFull) {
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
	if _, err := a.Send(ctx, a.ID(), messaging.Outgoing{Body: "C"}); !errors.Is(err, messaging.ErrFull) {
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
	if _, err := blocked.Send(ctx, a.ID(), messaging.Outgoing{}); !errors.Is(err, denied) {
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
		if _, err := a.Send(ctx, a.ID(), messaging.Outgoing{Body: body}); !errors.Is(err, want) {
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
				_, err := sender.Send(c, recipient.ID(), messaging.Outgoing{Body: "held"})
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
				if _, err := sender.Send(ctx, string(recipient.Inbox()), messaging.Outgoing{}); !errors.Is(err, messaging.ErrUnregistered) {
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
		_, err := a.Send(c, a.ID(), messaging.Outgoing{Body: "saved"})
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
		_, err := a.Send(c, a.ID(), messaging.Outgoing{Body: "not saved"})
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
				if _, err := sender.Send(ctx, receiver.ID(), messaging.Outgoing{Body: fmt.Sprintf("%d:%d", p, i)}); err != nil {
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

func TestMessagingContract(t *testing.T) {
	messagingtest.Run(t, func(t *testing.T, cfg messaging.Config) messagingtest.Backend {
		b, err := embedded.New(t.Context(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := b.Close(context.Background()); err != nil {
				t.Error(err)
			}
		})
		return messagingtest.Backend{Broker: b, Connect: func() messaging.Broker { return b }}
	})
}

func TestReadableIdentities(t *testing.T) {
	b, ctx := setup(t, config())
	for _, n := range []int{0, wordid.BatchSize + 1} {
		if _, err := b.ReserveIDs(ctx, n); !errors.Is(err, messaging.ErrInvalidArgument) {
			t.Fatalf("count %d: %v", n, err)
		}
	}
	ids, err := b.ReserveIDs(ctx, wordid.BatchSize)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, id := range ids {
		if !wordid.Valid(id) || seen[id] {
			t.Fatal("bad reservation", id)
		}
		seen[id] = true
	}
	agentID := "worker-" + ids[0]
	a, err := b.Register(ctx, agentID)
	if err != nil {
		t.Fatal(err)
	}
	channel, err := a.CreateChannel(ctx, "team", messaging.ChannelOptions{})
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := a.Send(ctx, a.ID(), messaging.Outgoing{Body: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	for prefix, id := range map[string]string{"inbox": string(a.Inbox()), "channel": string(channel), "message": string(receipt.MessageID)} {
		if !strings.HasPrefix(id, prefix+"-") || !wordid.Valid(strings.TrimPrefix(id, prefix+"-")) {
			t.Fatalf("%s identity %q", prefix, id)
		}
	}
	messages, err := a.Peek(ctx, options())
	if err != nil || len(messages) != 1 || messages[0].From != agentID || messages[0].ID != receipt.MessageID {
		t.Fatalf("messages %+v %v", messages, err)
	}
}

func TestShutdownJoinsEveryActiveOperation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		owner, cancel := context.WithCancel(t.Context())
		defer cancel()
		entered, canceled := make(chan struct{}, 2), make(chan struct{}, 2)
		releases := [2]chan struct{}{make(chan struct{}), make(chan struct{})}
		var once [2]sync.Once
		open := func(i int) { once[i].Do(func() { close(releases[i]) }) }
		cfg := config()
		cfg.Callbacks.AfterPublish = func(c messaging.PublishResultContext) {
			i := 0
			if c.AgentID == "second" {
				i = 1
			}
			entered <- struct{}{}
			<-c.Done()
			canceled <- struct{}{}
			<-releases[i]
		}
		broker, err := embedded.New(owner, cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			open(0)
			open(1)
			ctx, stop := context.WithTimeout(context.Background(), time.Second)
			defer stop()
			if err := broker.Close(ctx); err != nil {
				t.Error(err)
			}
		}()
		first := register(t, t.Context(), broker, "first")
		second := register(t, t.Context(), broker, "second")
		finished := [2]chan error{make(chan error, 1), make(chan error, 1)}
		for i, a := range []messaging.Agent{first, second} {
			go func() {
				_, err := a.Send(t.Context(), a.ID(), messaging.Outgoing{Body: "committed"})
				finished[i] <- err
			}()
		}
		<-entered
		<-entered
		cancel()
		<-canceled
		<-canceled
		closed := make(chan error, 1)
		go func() { closed <- broker.Close(t.Context()) }()
		synctest.Wait()
		select {
		case err := <-closed:
			t.Fatal("close returned with two admitted observers:", err)
		default:
		}
		if _, err := broker.Register(t.Context(), "late"); !errors.Is(err, messaging.ErrClosed) {
			t.Fatal("registration after shutdown:", err)
		}
		open(0)
		if err := <-finished[0]; err != nil {
			t.Fatal("first committed publication:", err)
		}
		synctest.Wait()
		select {
		case err := <-closed:
			t.Fatal("close returned before the last admitted observer:", err)
		default:
		}
		open(1)
		if err := <-finished[1]; err != nil {
			t.Fatal("second committed publication:", err)
		}
		if err := <-closed; err != nil {
			t.Fatal(err)
		}
	})
}

func TestOperationContextReachesReaders(t *testing.T) {
	type contextKey struct{}
	deadline := time.Now().Add(time.Minute)
	caller, cancel := context.WithDeadline(context.WithValue(t.Context(), contextKey{}, "caller-value"), deadline)
	defer cancel()
	check := func(ctx context.Context) {
		t.Helper()
		if ctx.Value(contextKey{}) != "caller-value" {
			t.Error("caller value was not preserved")
		}
		if got, ok := ctx.Deadline(); !ok || !got.Equal(deadline) {
			t.Errorf("deadline = %v, %v; want %v", got, ok, deadline)
		}
	}
	var events []messaging.EventKind
	var inbox messaging.QueueID
	observe := true
	cfg := config()
	cfg.Callbacks.OnEvent = func(c messaging.EventContext) {
		if !observe || c.Event.Kind != messaging.Inspected && c.Event.Kind != messaging.ConsumeFailed && c.Event.Kind != messaging.Consumed {
			return
		}
		check(c.Context)
		if c.Event.AgentID != "reader" || c.Event.RecipientID != "reader" || c.Event.Queue != inbox || c.Event.Count != 1 {
			t.Errorf("reader event lost metadata: %+v", c.Event)
		}
		if c.Event.Kind == messaging.Consumed && !errors.Is(c.Err(), context.Canceled) {
			t.Error("committed event did not retain caller cancellation:", c.Err())
		}
		events = append(events, c.Event.Kind)
	}
	broker, _ := setup(t, cfg)
	a := register(t, t.Context(), broker, "reader")
	inbox = a.Inbox()
	publish(t, caller, a, a, "saved-body", messaging.Normal)
	inspect(t, caller, a, "saved-body")
	failed := errors.New("save rejected")
	if n, err := a.Consume(caller, options(), func(ctx context.Context, batch []messaging.Message) error {
		check(ctx)
		if len(batch) != 1 || batch[0].Body != "saved-body" {
			t.Errorf("rejected batch: %+v", batch)
		}
		return failed
	}); n != 0 || !errors.Is(err, failed) {
		t.Fatalf("rejected save: count=%d err=%v", n, err)
	}
	if n, err := a.Consume(caller, options(), func(ctx context.Context, batch []messaging.Message) error {
		check(ctx)
		if len(batch) != 1 || batch[0].Body != "saved-body" {
			t.Errorf("retained batch: %+v", batch)
		}
		cancel()
		select {
		case <-ctx.Done():
		default:
			t.Error("handler missed caller cancellation")
		}
		if !errors.Is(ctx.Err(), context.Canceled) {
			t.Error("handler cancellation error:", ctx.Err())
		}
		return nil
	}); n != 1 || err != nil {
		t.Fatalf("saved after cancellation: count=%d err=%v", n, err)
	}
	if want := []messaging.EventKind{messaging.Inspected, messaging.ConsumeFailed, messaging.Consumed}; !reflect.DeepEqual(events, want) {
		t.Fatalf("reader events = %v, want %v", events, want)
	}
	observe = false
	inspect(t, t.Context(), a)
}

func TestPublishCallbackLifecycle(t *testing.T) {
	failure := errors.New("publication hook failed")
	for _, name := range []string{"success", "prepare_error", "invalid_candidate", "large_candidate", "before_error", "full", "after_only", "after_only_full", "invalid_input", "unknown_queue", "denied"} {
		t.Run(name, func(t *testing.T) {
			var mu sync.Mutex
			var order []string
			var outcome messaging.PublishResultContext
			record := func(stage string) { mu.Lock(); defer mu.Unlock(); order = append(order, stage) }
			cfg := config()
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
			b, ctx := setup(t, cfg)
			a := register(t, ctx, b, "a")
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
			if !errors.Is(err, wantErr) {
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

// BenchmarkPublishConsume measures warmed broker operations, including broker ID
// generation and ownership copies. Payload construction is outside the timed loop.
func BenchmarkPublishConsume(b *testing.B) {
	for _, size := range []int{1024, 16384} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			broker, err := embedded.New(b.Context(), config())
			if err != nil {
				b.Fatal(err)
			}
			b.Cleanup(func() {
				c, cancel := context.WithTimeout(context.Background(), time.Second)
				defer cancel()
				if err := broker.Close(c); err != nil {
					b.Error(err)
				}
			})
			a, err := broker.Register(b.Context(), "agent")
			if err != nil {
				b.Fatal(err)
			}
			out := messaging.Outgoing{Body: strings.Repeat("x", size)}
			handler := func(context.Context, []messaging.Message) error { return nil }
			cycle := func() {
				if _, err := a.Send(b.Context(), a.ID(), out); err != nil {
					b.Fatal(err)
				}
				if n, err := a.Consume(b.Context(), options(), handler); err != nil || n != 1 {
					b.Fatalf("consume %d %v", n, err)
				}
			}
			cycle()
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				cycle()
			}
		})
	}
}

// BenchmarkEmptyInboxes includes construction, registration and joined teardown.
// B/op is allocation traffic; it is not retained heap or whole-process RSS.
func BenchmarkEmptyInboxes(b *testing.B) {
	for _, count := range []int{1, 32} {
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			cfg := config()
			cfg.Limits.MaxAgents = count
			ids := make([]string, count)
			for i := range ids {
				ids[i] = fmt.Sprint(i)
			}
			b.ReportAllocs()
			for b.Loop() {
				broker, err := embedded.New(b.Context(), cfg)
				if err != nil {
					b.Fatal(err)
				}
				for _, id := range ids {
					if _, err := broker.Register(b.Context(), id); err != nil {
						b.Fatal(err)
					}
				}
				if err := broker.Close(b.Context()); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// BenchmarkBroadcast measures a publication followed by every recipient's save.
// Compare payload-size slopes across fanouts to distinguish bodies from headers.
func BenchmarkBroadcast(b *testing.B) {
	for _, fanout := range []int{1, 8, 32} {
		for _, size := range []int{1024, 16384} {
			b.Run(fmt.Sprintf("recipients=%d/bytes=%d", fanout, size), func(b *testing.B) {
				cfg := config()
				cfg.Limits.MaxAgents = fanout + 1
				broker, err := embedded.New(b.Context(), cfg)
				if err != nil {
					b.Fatal(err)
				}
				b.Cleanup(func() {
					ctx, cancel := context.WithTimeout(context.Background(), time.Second)
					defer cancel()
					if err := broker.Close(ctx); err != nil {
						b.Error(err)
					}
				})
				sender, err := broker.Register(b.Context(), "sender")
				if err != nil {
					b.Fatal(err)
				}
				members := make([]messaging.Agent, fanout)
				var queue messaging.QueueID
				for i := range members {
					members[i], err = broker.Register(b.Context(), fmt.Sprint(i))
					if err != nil {
						b.Fatal(err)
					}
					if i == 0 {
						queue, err = members[i].CreateChannel(b.Context(), "team", messaging.ChannelOptions{})
					} else {
						_, err = members[i].Subscribe(b.Context(), "team", messaging.ChannelOptions{})
					}
					if err != nil {
						b.Fatal(err)
					}
				}
				out := messaging.Outgoing{Body: strings.Repeat("x", size)}
				handler := func(context.Context, []messaging.Message) error { return nil }
				cycle := func() {
					if receipt, err := sender.Publish(b.Context(), queue, out); err != nil || receipt.Recipients != fanout {
						b.Fatalf("publish %+v %v", receipt, err)
					}
					for _, member := range members {
						if n, err := member.Consume(b.Context(), options(), handler); err != nil || n != 1 {
							b.Fatalf("consume %d %v", n, err)
						}
					}
				}
				cycle()
				b.ReportAllocs()
				b.ResetTimer()
				for b.Loop() {
					cycle()
				}
			})
		}
	}
}

// BenchmarkEmptyMemberships includes construction, joined subscriptions and Close.
// Like BenchmarkEmptyInboxes, this measures allocation traffic rather than RSS.
func BenchmarkEmptyMemberships(b *testing.B) {
	for _, count := range []int{1, 32} {
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			cfg := config()
			cfg.Limits.MaxAgents = count
			ids := make([]string, count)
			for i := range ids {
				ids[i] = fmt.Sprint(i)
			}
			b.ReportAllocs()
			for b.Loop() {
				broker, err := embedded.New(b.Context(), cfg)
				if err != nil {
					b.Fatal(err)
				}
				for i, id := range ids {
					member, err := broker.Register(b.Context(), id)
					if err != nil {
						b.Fatal(err)
					}
					if i == 0 {
						_, err = member.CreateChannel(b.Context(), "team", messaging.ChannelOptions{})
					} else {
						_, err = member.Subscribe(b.Context(), "team", messaging.ChannelOptions{})
					}
					if err != nil {
						b.Fatal(err)
					}
				}
				if err := broker.Close(b.Context()); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
