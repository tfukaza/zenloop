package broker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/code/brokerclient"
	wire "github.com/tfukaza/zenloop/internal/brokerwire"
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
	id, err := a.Subscribe(t.Context(), "team", messaging.ChannelOptions{})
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
	request := wire.Request{Protocol: wire.ProtocolVersion, Namespace: cfg.Namespace, Client: owner.ID, Secret: owner.Secret, Sequence: owner.Sequence + 1, Kind: "begin_delete", AgentID: []byte(a.ID()), Inbox: a.Inbox(), Queue: id, Token: "canceled-discard", Delete: &messaging.DeleteOptions{Discard: true}}
	m := s.change()
	m.channel(st.channels[id]).Closing = request.Token
	if _, _, err := m.dropChannel(t.Context(), st.channels[id], nil); err != nil {
		st.mu.Unlock()
		t.Fatal(err)
	}
	cancel()
	result := s.completeChannel(ctx, owner, request, fingerprint(request), wire.Response{}, m, ctx.Err())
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
