package garden_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/garden"
	"github.com/tfukaza/zenloop/internal/messagingwire"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/messaging/remote"
	"github.com/valkey-io/valkey-go"
)

func queueConfig() messaging.Config {
	return messaging.Config{Limits: messaging.Limits{MaxAgents: 16, MaxChannels: 8, MaxPendingMessages: 128, MaxPendingBytes: 1 << 20, MaxInboxMessages: 64, MaxInboxBytes: 1 << 19, MaxMessageBytes: 1 << 16}}
}

func readOptions() messaging.ReadOptions {
	return messaging.ReadOptions{MaxMessages: 64, MaxBytes: 1 << 20}
}

type gardenFixture struct {
	cfg    garden.Config
	server *garden.Server
}

func startGarden(t *testing.T, change func(*garden.Config)) *gardenFixture {
	t.Helper()
	binary := os.Getenv("ZENLOOP_TEST_VALKEY_BINARY")
	if binary == "" {
		t.Skip("set ZENLOOP_TEST_VALKEY_BINARY to run isolated real-Valkey integration")
	}
	if !filepath.IsAbs(binary) {
		t.Fatal("ZENLOOP_TEST_VALKEY_BINARY must be absolute")
	}
	base, err := os.MkdirTemp("", "zg-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	cfg := garden.Config{SocketPath: filepath.Join(base, "garden.sock"), Namespace: "test", DataDir: filepath.Join(base, "data"), ValkeyBinary: binary, Messaging: queueConfig(), MaxClients: 16, MaxPendingChannelOperations: 64, HeartbeatInterval: 200 * time.Millisecond, LeaseDuration: 10 * time.Second}
	if change != nil {
		change(&cfg)
	}
	g := &gardenFixture{cfg: cfg}
	g.start(t)
	t.Cleanup(func() { g.stop(t) })
	return g
}

func (g *gardenFixture) start(t *testing.T) {
	t.Helper()
	s, err := garden.Start(t.Context(), g.cfg)
	if err != nil {
		t.Fatal(err)
	}
	g.server = s
}
func (g *gardenFixture) stop(t *testing.T) {
	t.Helper()
	if g.server == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := g.server.Close(ctx); err != nil {
		t.Error("service cleanup:", err)
	}
	g.server = nil
}
func (g *gardenFixture) client(t *testing.T) *remote.Client {
	t.Helper()
	return remoteClient(t, g.cfg.SocketPath, g.cfg.Namespace)
}
func remoteClient(t *testing.T, socket, namespace string) *remote.Client {
	t.Helper()
	c, err := remote.New(t.Context(), remote.Config{SocketPath: socket, Namespace: namespace, RecoveryTimeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		if err := c.Close(ctx); err != nil && !errors.Is(err, messaging.ErrClosed) {
			t.Error("client cleanup:", err)
		}
	})
	return c
}
func registered(t *testing.T, b messaging.Broker, id string) messaging.Agent {
	t.Helper()
	a, err := b.Register(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if a.ID() != id || a.Inbox() == "" {
		t.Fatalf("bad registration: %q %q", a.ID(), a.Inbox())
	}
	return a
}
func published(t *testing.T, a messaging.Agent, to messaging.QueueID, body string, urgency messaging.Urgency) messaging.Receipt {
	t.Helper()
	r, err := a.Publish(t.Context(), to, messaging.Outgoing{Body: body, Urgency: urgency})
	if err != nil {
		t.Fatal(err)
	}
	if r.MessageID == "" || r.Queue != to || r.Recipients != 1 {
		t.Fatalf("bad receipt: %+v", r)
	}
	return r
}
func pending(t *testing.T, a messaging.Agent) []messaging.Message {
	t.Helper()
	ms, err := a.Peek(t.Context(), readOptions())
	if err != nil {
		t.Fatal(err)
	}
	return ms
}
func await(t *testing.T, c <-chan struct{}) {
	t.Helper()
	select {
	case <-c:
	case <-time.After(8 * time.Second):
		t.Fatal("operation did not reach synchronization gate")
	}
}
func doneError(t *testing.T, c <-chan error) error {
	t.Helper()
	select {
	case err := <-c:
		return err
	case <-time.After(8 * time.Second):
		t.Fatal("operation did not finish")
		return nil
	}
}
func unblock(t *testing.T) (chan struct{}, func()) {
	t.Helper()
	c := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(c) }) }
	t.Cleanup(release)
	return c, release
}

// Faults wait for the real server result, then discard the HTTP response.
// Gating the result lets cancellation race a known committed mutation.
type responseFault struct {
	pass    bool
	kind    string
	result  messagingwire.Response
	reached chan struct{}
	release chan struct{}
	once    sync.Once
}
type faultProxy struct {
	socket          string
	target          string
	mu              sync.Mutex
	fault           *responseFault
	transport       *http.Transport
	server          *http.Server
	blockHeartbeats atomic.Bool
	blockOperations atomic.Bool
	controlCalls    atomic.Int64
}

func newFaultProxy(t *testing.T, g *gardenFixture) *faultProxy {
	t.Helper()
	p := &faultProxy{socket: filepath.Join(filepath.Dir(g.cfg.SocketPath), "proxy.sock"), target: g.cfg.SocketPath}
	p.transport = &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", p.target)
	}}
	listener, err := net.Listen("unix", p.socket)
	if err != nil {
		t.Fatal(err)
	}
	p.server = &http.Server{Handler: http.HandlerFunc(p.serve)}
	stopped := make(chan struct{})
	go func() { defer close(stopped); _ = p.server.Serve(listener) }()
	t.Cleanup(func() { _ = p.server.Close(); p.transport.CloseIdleConnections(); <-stopped })
	return p
}
func (p *faultProxy) arm(t *testing.T, kind string, hold bool) *responseFault {
	t.Helper()
	f := &responseFault{kind: kind, reached: make(chan struct{}), release: make(chan struct{})}
	if !hold {
		close(f.release)
	}
	p.mu.Lock()
	p.fault = f
	p.mu.Unlock()
	if hold {
		t.Cleanup(func() { f.once.Do(func() { close(f.release) }) })
	}
	return f
}
func (p *faultProxy) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == messagingwire.OperationPath {
		p.controlCalls.Add(1)
	}
	if r.URL.Path == messagingwire.HeartbeatPath && p.blockHeartbeats.Load() {
		http.Error(w, "heartbeat unavailable", http.StatusServiceUnavailable)
		return
	}
	if r.URL.Path == messagingwire.OperationPath && p.blockOperations.Load() {
		http.Error(w, "control unavailable", http.StatusServiceUnavailable)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	var req messagingwire.Request
	_ = json.Unmarshal(body, &req)
	p.mu.Lock()
	f := p.fault
	if f != nil && ((r.URL.Path == messagingwire.OperationPath && req.Kind == f.kind && !req.ResolveOnly) || (r.URL.Path == messagingwire.OpenPath && f.kind == "open")) {
		p.fault = nil
	} else {
		f = nil
	}
	p.mu.Unlock()
	upstream, err := http.NewRequestWithContext(r.Context(), r.Method, "http://garden"+r.URL.RequestURI(), bytes.NewReader(body))
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	upstream.Header = r.Header.Clone()
	resp, err := p.transport.RoundTrip(upstream)
	if err != nil {
		http.Error(w, err.Error(), 502)
		return
	}
	defer resp.Body.Close()
	if f != nil {
		data, _ := io.ReadAll(resp.Body)
		_ = json.Unmarshal(data, &f.result)
		close(f.reached)
		<-f.release
		if f.pass {
			for k, vs := range resp.Header {
				for _, v := range vs {
					w.Header().Add(k, v)
				}
			}
			w.WriteHeader(resp.StatusCode)
			_, _ = w.Write(data)
			return
		}
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			_ = conn.Close()
		}
		return
	}
	for k, vs := range resp.Header {
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}
	_, _ = io.Copy(flushingWriter{w}, resp.Body)
}

type flushingWriter struct{ http.ResponseWriter }

func (w flushingWriter) Write(b []byte) (int, error) {
	n, err := w.ResponseWriter.Write(b)
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
	return n, err
}

func rawCall(t *testing.T, socket, path string, req messagingwire.Request) messagingwire.Response {
	t.Helper()
	data, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	resp, err := client.Post("http://garden"+path, "application/json", bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var result messagingwire.Response
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	return result
}
func rawOpen(t *testing.T, g *gardenFixture) messagingwire.Response {
	t.Helper()
	r := rawCall(t, g.cfg.SocketPath, messagingwire.OpenPath, messagingwire.Request{Protocol: messagingwire.ProtocolVersion, Namespace: g.cfg.Namespace})
	if r.Code != "" || r.Client == "" || r.Secret == "" {
		t.Fatalf("open: %+v", r)
	}
	return r
}
func credentials(g *gardenFixture, opened messagingwire.Response, seq uint64, kind string) messagingwire.Request {
	return messagingwire.Request{Protocol: messagingwire.ProtocolVersion, Namespace: g.cfg.Namespace, Client: opened.Client, Secret: opened.Secret, Sequence: seq, Kind: kind}
}

func privateValkey(t *testing.T, g *gardenFixture) valkey.Client {
	t.Helper()
	c, err := valkey.NewClient(valkey.ClientOption{InitAddress: []string{filepath.Join(g.cfg.DataDir, "v.sock")}, ForceSingleClient: true, DisableCache: true, DisableRetry: true, PipelineMultiplex: -1, DialCtxFn: func(ctx context.Context, address string, d *net.Dialer, _ *tls.Config) (net.Conn, error) {
		return d.DialContext(ctx, "unix", address)
	}})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func valkeyPID(t *testing.T, g *gardenFixture) int {
	t.Helper()
	c := privateValkey(t, g)
	defer c.Close()
	info, err := c.Do(t.Context(), c.B().Info().Section("server").Build()).ToString()
	if err != nil {
		t.Fatal(err)
	}
	var pid int
	for line := range strings.SplitSeq(info, "\n") {
		if strings.HasPrefix(line, "process_id:") {
			_, err = fmt.Sscanf(strings.TrimSpace(line), "process_id:%d", &pid)
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	if pid == 0 {
		t.Fatalf("no Valkey PID in %q", info)
	}
	return pid
}

type processConfig struct {
	SocketPath, Namespace, DataDir, ValkeyBinary string
	Limits                                       messaging.Limits
	MaxClients                                   int
	MaxPendingChannelOperations                  int
	HeartbeatInterval, LeaseDuration             time.Duration
}

func helperProcess(t *testing.T, g *gardenFixture) *exec.Cmd {
	t.Helper()
	data, err := json.Marshal(processConfig{SocketPath: g.cfg.SocketPath, Namespace: g.cfg.Namespace, DataDir: g.cfg.DataDir, ValkeyBinary: g.cfg.ValkeyBinary, Limits: g.cfg.Messaging.Limits, MaxClients: g.cfg.MaxClients, MaxPendingChannelOperations: g.cfg.MaxPendingChannelOperations, HeartbeatInterval: g.cfg.HeartbeatInterval, LeaseDuration: g.cfg.LeaseDuration})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestGardenServiceProcess$")
	cmd.Env = append(os.Environ(), "ZENLOOP_GARDEN_HELPER="+string(data))
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	ready := make(chan error, 1)
	go func() {
		line, err := bufio.NewReader(stdout).ReadString('\n')
		if err == nil && strings.TrimSpace(line) != "garden-ready" {
			err = fmt.Errorf("unexpected readiness %q", line)
		}
		ready <- err
	}()
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	select {
	case err = <-ready:
		if err != nil {
			t.Fatalf("helper readiness: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("helper startup timed out")
	}
	return cmd
}

func crashableService(t *testing.T, g *gardenFixture) *exec.Cmd {
	t.Helper()
	g.stop(t)
	process := helperProcess(t, g)
	child := privateValkey(t, g)
	t.Cleanup(func() {
		if g.server == nil {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			_ = child.Do(ctx, child.B().Shutdown().Save().Build()).Error()
		}
		child.Close()
	})
	return process
}

func TestGardenServiceProcess(t *testing.T) {
	raw := os.Getenv("ZENLOOP_GARDEN_HELPER")
	if raw == "" {
		t.Skip("subprocess fixture")
	}
	var cfg processConfig
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := garden.Start(context.Background(), garden.Config{SocketPath: cfg.SocketPath, Namespace: cfg.Namespace, DataDir: cfg.DataDir, ValkeyBinary: cfg.ValkeyBinary, Messaging: messaging.Config{Limits: cfg.Limits}, MaxClients: cfg.MaxClients, MaxPendingChannelOperations: cfg.MaxPendingChannelOperations, HeartbeatInterval: cfg.HeartbeatInterval, LeaseDuration: cfg.LeaseDuration}); err != nil {
		t.Fatal(err)
	}
	fmt.Println("garden-ready")
	select {}
}
