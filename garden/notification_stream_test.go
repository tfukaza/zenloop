package garden

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	wire "github.com/tfukaza/zenloop/internal/messagingwire"
	"github.com/tfukaza/zenloop/sdk/messaging"
)

// A blocked initial flush makes publication race stream establishment without
// relying on network buffering or a settling sleep.
func TestNotificationArrivalDuringReadyFlush(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	client := &clientState{ID: "receiver", Secret: "secret", Expires: time.Now().Add(time.Minute).UnixNano(), Runtime: runtimeState(ctx)}
	defer client.Runtime.cancel()
	agent := &agentState{ID: "agent", Inbox: "receiver", Client: client.ID}
	server := &Server{cfg: Config{Namespace: "test"}, store: &store{
		clients: map[string]*clientState{client.ID: client}, agents: map[string]*agentState{agent.ID: agent},
		inboxes: map[messaging.QueueID]*agentState{agent.Inbox: agent},
	}}
	request := httptest.NewRequest(http.MethodGet, wire.EventsPath, nil).WithContext(ctx)
	request.Header.Set("X-Zenloop-Protocol", strconv.Itoa(wire.ProtocolVersion))
	request.Header.Set("X-Zenloop-Client", client.ID)
	request.Header.Set("X-Zenloop-Namespace", "test")
	request.Header.Set("Authorization", "Bearer "+client.Secret)
	writer := &readyGateWriter{header: make(http.Header), events: make(chan wire.Notification, 8), ready: make(chan struct{}), release: make(chan struct{}), ctx: ctx}
	stopped := make(chan struct{})
	go func() { defer close(stopped); server.events(writer, request) }()
	t.Cleanup(func() { cancel(); <-stopped })
	select {
	case <-writer.ready:
	case <-ctx.Done():
		t.Fatal("stream did not reach Ready flush")
	}
	if first := <-writer.events; !first.Ready {
		t.Fatalf("first event is not Ready: %+v", first)
	}
	server.store.mu.Lock()
	server.wakeLocked("receiver")
	server.store.mu.Unlock()
	close(writer.release)
	select {
	case event := <-writer.events:
		if event.Inbox != agent.Inbox || event.Ready || event.Lifecycle || event.Code != "" {
			t.Fatalf("publication during Ready became untargeted: %+v", event)
		}
	case <-ctx.Done():
		t.Fatal("publication during Ready flush was lost")
	}
}

type readyGateWriter struct {
	header  http.Header
	events  chan wire.Notification
	ready   chan struct{}
	release chan struct{}
	once    sync.Once
	ctx     context.Context
}

func (w *readyGateWriter) Header() http.Header { return w.header }
func (w *readyGateWriter) WriteHeader(int)     {}
func (w *readyGateWriter) Write(data []byte) (int, error) {
	var event wire.Notification
	if err := json.Unmarshal(data, &event); err != nil {
		return 0, err
	}
	select {
	case w.events <- event:
		return len(data), nil
	case <-w.ctx.Done():
		return 0, w.ctx.Err()
	}
}
func (w *readyGateWriter) Flush() {
	w.once.Do(func() {
		close(w.ready)
		select {
		case <-w.release:
		case <-w.ctx.Done():
		}
	})
}
