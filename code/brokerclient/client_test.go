package brokerclient

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	wire "github.com/tfukaza/zenloop/internal/brokerwire"
	"github.com/tfukaza/zenloop/sdk/messaging"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestLateRegistrationCannotOutliveClient(t *testing.T) {
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(context.Canceled)
	ready := make(chan struct{})
	close(ready)
	c := &Client{ctx: ctx, cancel: cancel, cfg: Config{RecoveryTimeout: time.Second}, frame: 64 << 10, gate: make(chan struct{}, 1), online: ready, connected: true, agents: make(map[messaging.QueueID]*agent)}
	c.gate <- struct{}{}
	c.http = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		// A transport may return an already completed response as cancellation races.
		cancel(messaging.ErrClosed)
		data, _ := json.Marshal(wire.Response{Protocol: wire.ProtocolVersion, Inbox: "late-inbox"})
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(string(data)))}, nil
	})}
	_, _ = c.Register(t.Context(), "late-agent")
	c.wg.Wait()
	if len(c.agents) != 0 {
		t.Fatal("registration survived lifetime cancellation")
	}
}

func TestOversizePublishRejectsBeforeTransport(t *testing.T) {
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(context.Canceled)
	ready := make(chan struct{})
	close(ready)
	c := &Client{ctx: ctx, cancel: cancel, messageLimit: 8, cfg: Config{RecoveryTimeout: time.Second}, frame: 64 << 10, gate: make(chan struct{}, 1), online: ready}
	c.gate <- struct{}{}
	calls := 0
	c.http = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls++
		data, _ := json.Marshal(wire.Failure(messaging.ErrTooLarge))
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(string(data)))}, nil
	})}
	a := &agent{client: c, valid: true}
	if _, err := a.Publish(ctx, "target", messaging.Outgoing{Body: "ninebytes"}); !errors.Is(err, messaging.ErrTooLarge) {
		t.Fatal(err)
	}
	c.wg.Wait()
	if calls != 0 || c.seq != 0 || c.ctx.Err() != nil {
		t.Fatal("oversize candidate submitted or closed client")
	}
	if err := a.check(); err != nil {
		t.Fatal("oversize candidate invalidated handle:", err)
	}
}

func TestSubscribeSnapshotsOptionsBeforeQueuedRPC(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancelCause(context.Background())
		defer cancel(context.Canceled)
		ready := make(chan struct{})
		close(ready)
		c := &Client{ctx: ctx, cancel: cancel, cfg: Config{RecoveryTimeout: time.Second}, frame: 64 << 10, gate: make(chan struct{}, 1), online: ready, connected: true}
		c.http = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			var q wire.Request
			if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
				return nil, err
			}
			if q.Options == nil || q.Options.Echo == nil || !*q.Options.Echo {
				t.Error("queued subscription borrowed caller's mutable option")
			}
			data, _ := json.Marshal(wire.Response{Protocol: wire.ProtocolVersion, Queue: "team"})
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(string(data)))}, nil
		})}
		a := &agent{client: c, id: "a", inbox: "inbox", valid: true}
		echo := true
		done := make(chan error, 1)
		go func() { _, err := a.Subscribe(ctx, "team", messaging.ChannelOptions{Echo: &echo}); done <- err }()
		synctest.Wait()
		echo = false
		c.gate <- struct{}{}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		c.wg.Wait()
	})
}
