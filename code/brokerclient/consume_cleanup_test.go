package brokerclient

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	wire "github.com/tfukaza/zenloop/internal/brokerwire"
	"github.com/tfukaza/zenloop/sdk/messaging"
)

func TestConfirmedEmptyConsumeNeedsNoAbort(t *testing.T) {
	ctx, cancel := context.WithCancelCause(t.Context())
	ready := make(chan struct{})
	close(ready)
	c := &Client{ctx: ctx, cancel: cancel, cfg: Config{RecoveryTimeout: time.Second}, frame: 64 << 10,
		gate: make(chan struct{}, 1), online: ready, connected: true, agents: make(map[messaging.QueueID]*agent)}
	c.gate <- struct{}{}
	t.Cleanup(func() { cancel(context.Canceled); c.wg.Wait() })
	a := &agent{client: c, id: "receiver", inbox: "inbox", valid: true}
	var operations []string
	c.http = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		var request wire.Request
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			return nil, err
		}
		operations = append(operations, request.Kind)
		data, err := json.Marshal(wire.Response{Protocol: wire.ProtocolVersion})
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(string(data)))}, nil
	})}
	for range 2 {
		n, err := a.Consume(t.Context(), messaging.ReadOptions{MaxMessages: 1, MaxBytes: 1024}, func(context.Context, []messaging.Message) error {
			t.Error("empty handler ran")
			return nil
		})
		if n != 0 || err != nil {
			t.Fatalf("empty consume: %d %v", n, err)
		}
	}
	if !slices.Equal(operations, []string{"begin_consume", "begin_consume"}) {
		t.Fatalf("empty consume operations: %v", operations)
	}
}

func TestConsumeCleanupFailureClosesClient(t *testing.T) {
	ctx, cancel := context.WithCancelCause(t.Context())
	ready := make(chan struct{})
	close(ready)
	c := &Client{ctx: ctx, cancel: cancel, cfg: Config{RecoveryTimeout: time.Second}, frame: 64 << 10,
		messageLimit: 1024, gate: make(chan struct{}, 1), online: ready, connected: true,
		agents: make(map[messaging.QueueID]*agent)}
	c.gate <- struct{}{}
	t.Cleanup(func() { cancel(context.Canceled); c.wg.Wait() })
	a := &agent{client: c, id: "receiver", inbox: "inbox", valid: true}
	c.agents[a.inbox] = a
	c.http = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		var request wire.Request
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			return nil, err
		}
		response := wire.Response{Protocol: wire.ProtocolVersion}
		switch request.Kind {
		case "begin_consume":
			response.Messages = []wire.Message{{ID: "message", From: []byte("sender"), Queue: "inbox", Body: []byte("retain"), Urgency: messaging.Normal}}
		case "abort_consume":
			response = wire.Failure(messaging.ErrBusy)
			response.Protocol = wire.ProtocolVersion
		default:
			t.Errorf("unexpected transport operation after failed cleanup: %s", request.Kind)
		}
		data, err := json.Marshal(response)
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(string(data)))}, nil
	})}
	failure := errors.New("save rejected")
	n, err := a.Consume(t.Context(), messaging.ReadOptions{MaxMessages: 1, MaxBytes: 1024}, func(_ context.Context, messages []messaging.Message) error {
		if len(messages) != 1 || messages[0].ID != "message" || messages[0].Body != "retain" {
			t.Errorf("unexpected reserved batch: %+v", messages)
		}
		return failure
	})
	if n != 0 || !errors.Is(err, failure) {
		t.Fatalf("cleanup replaced original save failure: %d %v", n, err)
	}
	if _, err := a.Publish(t.Context(), "target", messaging.Outgoing{Body: "unsafe retry"}); !errors.Is(err, messaging.ErrClosed) {
		t.Fatalf("unreleased reservation left a healthy client: %v", err)
	}
	if !errors.Is(c.cause(), messaging.ErrBusy) {
		t.Fatalf("terminal cause lost failed abort: %v", c.cause())
	}
}
