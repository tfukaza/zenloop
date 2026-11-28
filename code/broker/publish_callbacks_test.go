package broker_test

import (
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/tfukaza/zenloop/code/broker"
	"github.com/tfukaza/zenloop/sdk/messaging"
)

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
			queue, err := a.Subscribe(ctx, "team", messaging.ChannelOptions{Echo: &yes})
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
				wantErr = messaging.ErrUnknownQueue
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
		_, err := a.Publish(t.Context(), a.Inbox(), messaging.Outgoing{Body: "committed"})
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
