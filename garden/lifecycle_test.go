package garden_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/garden"
	"github.com/tfukaza/zenloop/internal/messagingwire"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/messaging/remote"
	"github.com/tfukaza/zenloop/sdk/model"
)

func TestHeartbeatExpiryDiscardsOnlyItsClient(t *testing.T) {
	g := startGarden(t, func(c *garden.Config) {
		c.HeartbeatInterval = 100 * time.Millisecond
		c.LeaseDuration = 1500 * time.Millisecond
		c.MaxClients = 2
		c.Messaging.Limits.MaxAgents = 2
	})
	abandoned := rawOpen(t, g)
	req := credentials(g, abandoned, 1, "register")
	req.AgentID = []byte("abandoned")
	old := rawCall(t, g.cfg.SocketPath, messagingwire.OperationPath, req)
	if old.Code != "" {
		t.Fatal(old.Code)
	}
	liveClient := g.client(t)
	receiver := registered(t, liveClient, "live")
	req = credentials(g, abandoned, 2, "publish")
	req.AgentID = []byte("abandoned")
	req.Inbox = old.Inbox
	req.Queue = receiver.Inbox()
	req.Outgoing.Body = []byte("already sent")
	sent := rawCall(t, g.cfg.SocketPath, messagingwire.OperationPath, req)
	if sent.Code != "" {
		t.Fatal(sent.Code)
	}
	req.Sequence = 3
	req.Queue = old.Inbox
	req.Outgoing.Body = []byte("discard on expiry")
	if r := rawCall(t, g.cfg.SocketPath, messagingwire.OperationPath, req); r.Code != "" {
		t.Fatal(r.Code)
	}
	req = credentials(g, abandoned, 4, "begin_consume")
	req.AgentID = []byte("abandoned")
	req.Inbox = old.Inbox
	req.Token = "active-save"
	req.Read = readOptions()
	if r := rawCall(t, g.cfg.SocketPath, messagingwire.OperationPath, req); r.Code != "" {
		t.Fatalf("begin: %+v", r)
	}
	timer := time.NewTimer(2*g.cfg.LeaseDuration + 100*time.Millisecond)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
	if ms := pending(t, receiver); len(ms) != 1 || ms[0].ID != sent.Receipt.MessageID {
		t.Fatalf("live heartbeat or other delivery lost: %+v", ms)
	}
	expired := rawCall(t, g.cfg.SocketPath, messagingwire.HeartbeatPath, credentials(g, abandoned, 0, ""))
	if expired.Code != messagingwire.Expired {
		t.Fatalf("expired heartbeat revived client: %+v", expired)
	}
	fresh := registered(t, liveClient, "abandoned")
	if fresh.Inbox() == old.Inbox {
		t.Fatal("expired inbox reused")
	}
	req = credentials(g, abandoned, 5, "commit_consume")
	req.AgentID = []byte("abandoned")
	req.Inbox = old.Inbox
	req.Token = "active-save"
	if r := rawCall(t, g.cfg.SocketPath, messagingwire.OperationPath, req); r.Code != messagingwire.Expired {
		t.Fatalf("expired commit: %+v", r)
	}
	_ = rawOpen(t, g)
}

func TestServiceSocketSafetyAndConfiguration(t *testing.T) {
	g := startGarden(t, nil)
	for _, entry := range []struct {
		path string
		mode os.FileMode
	}{{g.cfg.DataDir, 0700}, {g.cfg.SocketPath, 0600}, {filepath.Join(g.cfg.DataDir, "v.sock"), 0600}} {
		info, err := os.Stat(entry.path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != entry.mode {
			t.Fatalf("%s permissions %o, want %o", entry.path, info.Mode().Perm(), entry.mode)
		}
	}
	if other, err := garden.Start(t.Context(), g.cfg); err == nil {
		_ = other.Close(t.Context())
		t.Fatal("second service writer accepted")
	}
	if _, err := remote.New(t.Context(), remote.Config{SocketPath: g.cfg.SocketPath, Namespace: "wrong"}); err == nil {
		t.Fatal("wrong namespace accepted")
	}
	g.stop(t)
	target := filepath.Join(filepath.Dir(g.cfg.SocketPath), "precious")
	if err := os.WriteFile(target, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, g.cfg.SocketPath); err != nil {
		t.Fatal(err)
	}
	if other, err := garden.Start(t.Context(), g.cfg); err == nil {
		_ = other.Close(t.Context())
		t.Fatal("symlink socket accepted")
	}
	if content, err := os.ReadFile(target); err != nil || string(content) != "keep" {
		t.Fatalf("socket handling changed file: %q %v", content, err)
	}
	_ = os.Remove(g.cfg.SocketPath)
	g.start(t)
}

func TestProtocolRejectsTrailingAndOversizedJSON(t *testing.T) {
	g := startGarden(t, nil)
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", g.cfg.SocketPath)
	}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	for _, body := range []string{`{"Namespace":"test"} {}`, strings.Repeat(" ", 5<<20) + `{}`} {
		resp, err := client.Post("http://garden"+messagingwire.OpenPath, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
		_ = resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		var result messagingwire.Response
		if err := json.Unmarshal(bytes.TrimSpace(data), &result); err == nil && result.Code == "" {
			t.Fatalf("bad JSON accepted with status %d: %s", resp.StatusCode, data)
		}
	}
}

type deliveryModel struct {
	received chan model.Request
	calls    *atomic.Int32
}

func (deliveryModel) ModelID() string { return "test" }

func (m deliveryModel) Generate(_ context.Context, r model.Request) (model.Response, error) {
	if m.calls.Add(1) != 1 {
		return model.Response{}, errors.New("unexpected duplicate inference")
	}
	select {
	case m.received <- r:
	default:
		return model.Response{}, errors.New("unexpected duplicate inference")
	}
	return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"}), StopReason: model.Complete}, nil
}

func TestRemoteNotificationDeliversThroughSDK(t *testing.T) {
	g := startGarden(t, nil)
	host := g.client(t)
	publisher := g.client(t)
	lead := registered(t, publisher, "lead")
	requests := make(chan model.Request, 1)
	var calls atomic.Int32
	s, err := sdk.NewSession(t.Context(), &sdk.Agent{Parameters: agentctx.AgentParameters{Model: deliveryModel{received: requests, calls: &calls}}}, sdk.SessionConfig{WorkingDir: t.TempDir(), Messaging: host})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := s.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	receipt := published(t, lead, s.Inbox(), "exact remote payload", messaging.Normal)
	select {
	case request := <-requests:
		if request.Messages().Len() != 1 || request.Messages().At(0).Role() != model.User || strings.Count(request.Messages().At(0).Text(), "exact remote payload") != 1 || !strings.Contains(request.Messages().At(0).Text(), string(receipt.MessageID)) || !strings.Contains(request.Messages().At(0).Text(), "from lead") {
			t.Fatalf("wrong delivered conversation: %+v", request.Messages())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("notification did not schedule inference")
	}
	if err := s.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(s.Tasks()) != 1 || calls.Load() != 1 {
		t.Fatal("duplicate task scheduled")
	}
}

func TestLostOpenExpiresAcrossServiceRestart(t *testing.T) {
	g := startGarden(t, func(c *garden.Config) {
		c.MaxClients = 1
		c.HeartbeatInterval = 100 * time.Millisecond
		c.LeaseDuration = time.Second
	})
	proxy := newFaultProxy(t, g)
	fault := proxy.arm(t, "open", false)
	if c, err := remote.New(t.Context(), remote.Config{SocketPath: proxy.socket, Namespace: g.cfg.Namespace}); err == nil {
		_ = c.Close(t.Context())
		t.Fatal("lost handshake silently recovered a different client")
	}
	await(t, fault.reached)
	if fault.result.Code != "" || fault.result.Client == "" || fault.result.Secret == "" {
		t.Fatalf("initial Open did not commit: %+v", fault.result)
	}
	if full := rawCall(t, g.cfg.SocketPath, messagingwire.OpenPath, messagingwire.Request{Protocol: messagingwire.ProtocolVersion, Namespace: g.cfg.Namespace}); !errors.Is(full.Error(), messaging.ErrFull) {
		t.Fatalf("lost Open bypassed client quota: %+v", full)
	}
	g.stop(t)
	timer := time.NewTimer(g.cfg.LeaseDuration + 100*time.Millisecond)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
	g.start(t)
	expired := rawCall(t, g.cfg.SocketPath, messagingwire.HeartbeatPath, credentials(g, fault.result, 0, ""))
	if expired.Code != messagingwire.Expired {
		t.Fatalf("overdue persisted lease renewed after restart: %+v", expired)
	}
	_ = rawOpen(t, g)
}

func TestLeaseExpiryCancelsActiveLocalHandler(t *testing.T) {
	g := startGarden(t, func(c *garden.Config) {
		c.HeartbeatInterval = 100 * time.Millisecond
		c.LeaseDuration = 1500 * time.Millisecond
	})
	proxy := newFaultProxy(t, g)
	c := remoteClient(t, proxy.socket, g.cfg.Namespace)
	a := registered(t, c, "a")
	published(t, a, a.Inbox(), "expired reservation", messaging.Normal)
	entered := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := a.Consume(t.Context(), readOptions(), func(ctx context.Context, _ []messaging.Message) error { close(entered); <-ctx.Done(); return ctx.Err() })
		done <- err
	}()
	await(t, entered)
	proxy.blockHeartbeats.Store(true)
	if err := doneError(t, done); err == nil {
		t.Fatal("expired handler reported a successful save")
	}
	if _, err := a.Peek(t.Context(), readOptions()); !errors.Is(err, messaging.ErrClosed) || !errors.Is(err, remote.ErrSessionExpired) {
		t.Fatalf("lease expiry did not fence client: %v", err)
	}
	replacement := g.client(t)
	fresh := registered(t, replacement, "a")
	if fresh.Inbox() == a.Inbox() {
		t.Fatal("expired registration revived")
	}
	if ms := pending(t, fresh); len(ms) != 0 {
		t.Fatalf("expired delivery leaked to replacement: %+v", ms)
	}
}
