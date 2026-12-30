package broker

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/code/brokerclient"
	wire "github.com/tfukaza/zenloop/code/internal/brokerwire"
	"github.com/tfukaza/zenloop/sdk/messaging"
)

func TestCanceledDiscardDoesNotCommitStagedDrops(t *testing.T) {
	binary := os.Getenv("ZENLOOP_TEST_VALKEY_BINARY")
	if binary == "" {
		t.Skip("set ZENLOOP_TEST_VALKEY_BINARY for isolated real-Valkey test")
	}
	base, err := os.MkdirTemp("/tmp", "zb-cancel-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	cfg := Config{SocketPath: filepath.Join(base, "broker.sock"), DataDir: filepath.Join(base, "data"), Namespace: "cancel", ValkeyBinary: binary, MaxClients: 4, MaxPendingChannelOperations: 8, Messaging: messaging.Config{Limits: messaging.Limits{MaxAgents: 4, MaxChannels: 4, MaxPendingMessages: 16, MaxPendingBytes: 1024, MaxInboxMessages: 8, MaxInboxBytes: 512, MaxMessageBytes: 128}}}
	s, err := Start(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		_ = s.Close(ctx)
	})
	c, err := brokerclient.New(t.Context(), brokerclient.Config{SocketPath: cfg.SocketPath, Namespace: cfg.Namespace})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	lead, err := c.Register(t.Context(), "lead")
	if err != nil {
		t.Fatal(err)
	}
	a, err := c.Register(t.Context(), "a")
	if err != nil {
		t.Fatal(err)
	}
	b, err := c.Register(t.Context(), "b")
	if err != nil {
		t.Fatal(err)
	}
	id, err := a.CreateChannel(t.Context(), "team", messaging.ChannelOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = b.Subscribe(t.Context(), "team", messaging.ChannelOptions{}); err != nil {
		t.Fatal(err)
	}
	sent, err := lead.Publish(t.Context(), id, messaging.Outgoing{Body: "retained"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	st := s.store
	st.mu.Lock()
	var owner *clientState
	for _, state := range st.clients {
		owner = state
	}
	request := wire.Request{Protocol: wire.ProtocolVersion, Namespace: cfg.Namespace, Client: owner.ID, Secret: owner.Secret, Sequence: owner.Sequence + 1, Kind: "begin_delete", AgentID: []byte(a.ID()), Inbox: a.Inbox(), Queue: id, Token: "canceled-discard", Delete: &wire.DeleteOptions{Discard: true}}
	m := s.change()
	m.channel(st.channels[id]).Closing = request.Token
	if _, _, err := m.dropChannel(t.Context(), st.channels[id], nil); err != nil {
		st.mu.Unlock()
		t.Fatal(err)
	}
	cancel()
	result := s.completeChannel(ctx, owner, request, fingerprint(request), wire.Response{}, m, request.Queue, ctx.Err())
	if !errors.Is(result.Error(), context.Canceled) {
		t.Fatalf("discard result %+v", result)
	}
	for _, agent := range []messaging.Agent{a, b} {
		request.Sequence++
		request.Kind = "peek"
		request.AgentID = []byte(agent.ID())
		request.Inbox = agent.Inbox()
		request.Read = messaging.ReadOptions{MaxMessages: 8, MaxBytes: 128}
		request.Token = ""
		request.Delete = nil
		got := s.operation(t.Context(), request)
		if got.Code != "" || len(got.Messages) != 1 || got.Messages[0].ID != sent.MessageID || string(got.Messages[0].Body) != "retained" {
			t.Fatalf("canceled discard changed recipient %+v", got)
		}
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.channels[id] == nil || st.channels[id].Closing != "" || st.count != 2 || st.bytes != 16 || st.payloads[sent.MessageID].Deliveries != 2 {
		t.Fatal("canceled discard committed partial metadata/accounting")
	}
}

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

func TestSequencePrecisionBoundary(t *testing.T) {
	current := &clientState{Sequence: wire.MaxSequence - 1}
	request := wire.Request{Sequence: wire.MaxSequence}
	if result, cached := sequenceResult(current, request, "last"); cached {
		t.Fatalf("last precise sequence rejected: %+v", result)
	}
	current.Sequence = wire.MaxSequence
	current.Fingerprint = "last"
	current.Result = wire.Response{Count: 7}
	if result, cached := sequenceResult(current, request, "last"); !cached || result.Count != 7 {
		t.Fatalf("last precise result not replayed: %+v %v", result, cached)
	}
	for _, sequence := range []uint64{wire.MaxSequence + 1, 0, wire.MaxSequence - 1} {
		request.Sequence = sequence
		if result, cached := sequenceResult(current, request, "last"); !cached || result.Code != wire.Stale {
			t.Fatalf("exhausted sequence %d accepted: %+v %v", sequence, result, cached)
		}
	}
}

func TestTransportRejectsAmbiguousOrIncompleteConfiguration(t *testing.T) {
	for _, cfg := range []Config{
		{},
		{SocketPath: "relative"},
		{SocketPath: "/tmp/local.sock", ListenAddress: "127.0.0.1:8443"},
		{SocketPath: "/tmp/local.sock", TLSConfig: &tls.Config{}},
		{SocketPath: "/tmp/local.sock", AllowedClientIdentities: []string{"spiffe://demo/lead"}},
		{ListenAddress: "127.0.0.1:8443", TLSConfig: &tls.Config{}},
		{ListenAddress: "127.0.0.1:8443", TLSConfig: &tls.Config{Certificates: []tls.Certificate{{}}, ClientCAs: x509.NewCertPool()}, AllowedClientIdentities: []string{"spiffe://demo/lead"}},
	} {
		if err := cfg.resolveTransport(); !errors.Is(err, messaging.ErrInvalidArgument) {
			t.Fatalf("bad transport accepted: %+v, %v", cfg, err)
		}
	}
	local := Config{SocketPath: "/tmp/local.sock"}
	if err := local.resolveTransport(); err != nil {
		t.Fatal(err)
	}
}

func TestHostAdministrationIncludesPendingContinuations(t *testing.T) {
	server := &Server{store: &store{pending: map[string]*pendingState{"host": {Kind: "begin_host_delete"}, "agent": {Kind: "begin_delete"}}}}
	for _, test := range []struct {
		kind, token string
		deny        bool
	}{
		{"host_queues", "", true}, {"begin_host_delete", "", true},
		{"finish_channel", "host", true}, {"cancel_channel", "host", true},
		{"finish_channel", "agent", false}, {"cancel_channel", "agent", false},
		{"finish_channel", "unknown", false}, {"queues", "", false},
	} {
		if got := server.hostOperation(wire.Request{Kind: test.kind, Token: test.token}); got != test.deny {
			t.Fatalf("%s/%s host=%v", test.kind, test.token, got)
		}
	}
}
