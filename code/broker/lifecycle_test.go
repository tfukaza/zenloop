package broker_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/code/broker"
	"github.com/tfukaza/zenloop/code/brokerclient"
	wire "github.com/tfukaza/zenloop/code/internal/brokerwire"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/model"
)

func TestHeartbeatExpiryDiscardsOnlyItsClient(t *testing.T) {
	g := startBroker(t, func(c *broker.Config) {
		c.HeartbeatInterval = 100 * time.Millisecond
		c.LeaseDuration = 1500 * time.Millisecond
		c.MaxClients = 2
		c.Messaging.Limits.MaxAgents = 2
	})
	abandoned := rawOpen(t, g)
	req := credentials(g, abandoned, 1, "register")
	req.AgentID = []byte("abandoned")
	old := rawCall(t, g.cfg.SocketPath, wire.OperationPath, req)
	if old.Code != "" {
		t.Fatal(old.Code)
	}
	liveClient := g.client(t)
	receiver := registered(t, liveClient, "live")
	req = credentials(g, abandoned, 2, "publish")
	req.AgentID = []byte("abandoned")
	req.Inbox = old.Inbox
	req.RecipientID = []byte(receiver.ID())
	req.Outgoing.Body = []byte("already sent")
	sent := rawCall(t, g.cfg.SocketPath, wire.OperationPath, req)
	if sent.Code != "" {
		t.Fatal(sent.Code)
	}
	req.Sequence = 3
	req.RecipientID = []byte("abandoned")
	req.Outgoing.Body = []byte("discard on expiry")
	if r := rawCall(t, g.cfg.SocketPath, wire.OperationPath, req); r.Code != "" {
		t.Fatal(r.Code)
	}
	req = credentials(g, abandoned, 4, "begin_consume")
	req.AgentID = []byte("abandoned")
	req.Inbox = old.Inbox
	req.Token = "active-save"
	req.Read = readOptions()
	if r := rawCall(t, g.cfg.SocketPath, wire.OperationPath, req); r.Code != "" {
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
	expired := rawCall(t, g.cfg.SocketPath, wire.HeartbeatPath, credentials(g, abandoned, 0, ""))
	if expired.Code != wire.Expired {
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
	if r := rawCall(t, g.cfg.SocketPath, wire.OperationPath, req); r.Code != wire.Expired {
		t.Fatalf("expired commit: %+v", r)
	}
	_ = rawOpen(t, g)
}

func TestServiceSocketSafetyAndConfiguration(t *testing.T) {
	g := startBroker(t, nil)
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
	if other, err := broker.Start(t.Context(), g.cfg); err == nil {
		_ = other.Close(t.Context())
		t.Fatal("second service writer accepted")
	}
	if _, err := brokerclient.New(t.Context(), brokerclient.Config{SocketPath: g.cfg.SocketPath, Namespace: "wrong"}); err == nil {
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
	if other, err := broker.Start(t.Context(), g.cfg); err == nil {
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
	g := startBroker(t, nil)
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", g.cfg.SocketPath)
	}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	for _, body := range []string{`{"Namespace":"test"} {}`, strings.Repeat(" ", 5<<20) + `{}`} {
		resp, err := client.Post("http://broker"+wire.OpenPath, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
		_ = resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		var result wire.Response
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
	g := startBroker(t, nil)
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
	receipt := sent(t, lead, s.ID(), "exact remote payload", messaging.Normal)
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
	if s.Snapshot().Status == sdk.AgentUnassigned || calls.Load() != 1 {
		t.Fatal("duplicate task scheduled")
	}
}

func TestLostOpenExpiresAcrossServiceRestart(t *testing.T) {
	g := startBroker(t, func(c *broker.Config) {
		c.MaxClients = 1
		c.HeartbeatInterval = 100 * time.Millisecond
		c.LeaseDuration = time.Second
	})
	proxy := newFaultProxy(t, g)
	fault := proxy.arm(t, "open", false)
	if c, err := brokerclient.New(t.Context(), brokerclient.Config{SocketPath: proxy.socket, Namespace: g.cfg.Namespace}); err == nil {
		_ = c.Close(t.Context())
		t.Fatal("lost handshake silently recovered a different client")
	}
	await(t, fault.reached)
	if fault.result.Code != "" || fault.result.Client == "" || fault.result.Secret == "" {
		t.Fatalf("initial Open did not commit: %+v", fault.result)
	}
	if full := rawCall(t, g.cfg.SocketPath, wire.OpenPath, wire.Request{Protocol: wire.ProtocolVersion, Namespace: g.cfg.Namespace}); !errors.Is(full.Error(), messaging.ErrFull) {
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
	expired := rawCall(t, g.cfg.SocketPath, wire.HeartbeatPath, credentials(g, fault.result, 0, ""))
	if expired.Code != wire.Expired {
		t.Fatalf("overdue persisted lease renewed after restart: %+v", expired)
	}
	_ = rawOpen(t, g)
}

func TestLeaseExpiryCancelsActiveLocalHandler(t *testing.T) {
	g := startBroker(t, func(c *broker.Config) {
		c.HeartbeatInterval = 100 * time.Millisecond
		c.LeaseDuration = 1500 * time.Millisecond
	})
	proxy := newFaultProxy(t, g)
	c := remoteClient(t, proxy.socket, g.cfg.Namespace)
	a := registered(t, c, "a")
	sent(t, a, a.ID(), "expired reservation", messaging.Normal)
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
	if _, err := a.Peek(t.Context(), readOptions()); !errors.Is(err, messaging.ErrClosed) || !errors.Is(err, brokerclient.ErrSessionExpired) {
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

func TestHTTPRejectsMalformedRequestsBeforeAdmission(t *testing.T) {
	g := startBroker(t, nil)
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", g.cfg.SocketPath)
	}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	t.Run("superseded route", func(t *testing.T) {
		response, err := client.Post("http://broker/v4/open", "application/json", strings.NewReader(`{"Protocol":1,"Namespace":"test"}`))
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusNotFound {
			t.Fatalf("superseded broker route returned %d", response.StatusCode)
		}
	})
	for _, body := range []string{
		`{"Unexpected":true}`,
		`{"Outgoing":{"Body":"AP8=","Unexpected":true}}`,
		`{"Read":{"MaxMessages":1,"Unexpected":true}}`,
		`{"Options":{"Unexpected":true}}`,
		`{"Delete":{"Unexpected":true}}`,
		`{"AgentID":"!"}`,
		`{} {}`,
		`{} invalid`,
	} {
		t.Run(body, func(t *testing.T) {
			response, err := client.Post("http://broker"+wire.OpenPath, "application/json", strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			var result wire.Response
			if err = json.NewDecoder(response.Body).Decode(&result); err != nil {
				t.Fatal(err)
			}
			if !errors.Is(result.Error(), messaging.ErrInvalidArgument) || result.Client != "" {
				t.Fatalf("malformed request admitted: %+v", result)
			}
		})
	}
	_ = rawOpen(t, g)
}

func demoTLS(t *testing.T) (*tls.Config, map[string]*tls.Config) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Broker test CA"}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, ca, ca, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	ca, err = x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	sign := func(serial int64, identity string, expired bool) tls.Certificate {
		leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		cert := &x509.Certificate{SerialNumber: big.NewInt(serial), NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature}
		if identity == "server" {
			cert.DNSNames = []string{"broker"}
			cert.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
		} else {
			uri, _ := url.Parse("spiffe://zenloop.demo/workload/" + identity)
			cert.URIs = []*url.URL{uri}
			cert.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
		}
		if expired {
			cert.NotAfter = now.Add(-time.Minute)
		}
		raw, err := x509.CreateCertificate(rand.Reader, cert, ca, &leafKey.PublicKey, key)
		if err != nil {
			t.Fatal(err)
		}
		return tls.Certificate{Certificate: [][]byte{raw}, PrivateKey: leafKey}
	}
	server := &tls.Config{Certificates: []tls.Certificate{sign(2, "server", false)}, ClientCAs: roots}
	clients := map[string]*tls.Config{}
	for i, name := range []string{"lead", "worker", "stranger", "expired"} {
		clients[name] = &tls.Config{RootCAs: roots, ServerName: "broker", MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{sign(int64(i+3), name, name == "expired")}}
	}
	clients["missing"] = &tls.Config{RootCAs: roots, ServerName: "broker", MinVersion: tls.VersionTLS13}
	return server, clients
}

func tlsHTTP(t *testing.T, cfg *tls.Config) *http.Client {
	t.Helper()
	transport := &http.Transport{TLSClientConfig: cfg, DisableKeepAlives: true}
	t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{Transport: transport, Timeout: 3 * time.Second}
}

func tlsCall(t *testing.T, client *http.Client, endpoint, path string, request wire.Request) wire.Response {
	t.Helper()
	data, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Post(endpoint+path, "application/json", bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var result wire.Response
	if err = json.NewDecoder(response.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	return result
}

func TestTLSWorkloadIsolationAndRecovery(t *testing.T) {
	serverTLS, clients := demoTLS(t)
	g := startBroker(t, func(c *broker.Config) {
		c.SocketPath = ""
		c.ListenAddress = "127.0.0.1:0"
		c.TLSConfig = serverTLS
		c.AllowedClientIdentities = []string{"spiffe://zenloop.demo/workload/lead", "spiffe://zenloop.demo/workload/worker"}
	})
	endpoint := "https://" + g.server.Addr().String()
	lead, worker := tlsHTTP(t, clients["lead"]), tlsHTTP(t, clients["worker"])
	opened := tlsCall(t, lead, endpoint, wire.OpenPath, wire.Request{Protocol: wire.ProtocolVersion, Namespace: "test"})
	if opened.Error() != nil || opened.Client == "" {
		t.Fatalf("valid baseline rejected: %+v", opened)
	}
	for _, name := range []string{"missing", "stranger", "expired"} {
		t.Run(name, func(t *testing.T) {
			client := tlsHTTP(t, clients[name])
			response, err := client.Post(endpoint+wire.OpenPath, "application/json", bytes.NewBufferString(`{}`))
			if err == nil {
				response.Body.Close()
				t.Fatal("invalid client completed HTTP request")
			}
		})
	}
	// A foreign CA must fail even when its leaf has an allowed URI.
	_, foreign := demoTLS(t)
	foreign["lead"].RootCAs = clients["lead"].RootCAs
	// Mutating caller-owned inputs cannot change the running service's trust.
	originalDER := bytes.Clone(serverTLS.Certificates[0].Certificate[0])
	originalRoots := serverTLS.ClientCAs.Clone()
	serverTLS.Certificates[0].Certificate[0][0] ^= 0xff
	g.cfg.AllowedClientIdentities[0] = "spiffe://zenloop.demo/workload/stranger"
	foreignLeaf, err := x509.ParseCertificate(foreign["lead"].Certificates[0].Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	serverTLS.ClientCAs.AddCert(foreignLeaf)
	if result := tlsCall(t, lead, endpoint, wire.HeartbeatPath, wire.Request{Protocol: wire.ProtocolVersion, Namespace: "test", Client: opened.Client, Secret: opened.Secret}); result.Error() != nil {
		t.Fatalf("snapshot changed valid client access: %+v", result)
	}
	response, err := tlsHTTP(t, foreign["lead"]).Get(endpoint + wire.EventsPath)
	if err == nil {
		response.Body.Close()
		t.Fatal("foreign CA client admitted")
	}
	copy(serverTLS.Certificates[0].Certificate[0], originalDER)
	serverTLS.ClientCAs = originalRoots
	g.cfg.AllowedClientIdentities[0] = "spiffe://zenloop.demo/workload/lead"
	response, err = (&http.Client{Timeout: 3 * time.Second}).Get("http://" + g.server.Addr().String() + wire.OpenPath)
	if err == nil {
		response.Body.Close()
		if response.StatusCode < 400 {
			t.Fatal("plaintext request admitted")
		}
	}
	request := wire.Request{Protocol: wire.ProtocolVersion, Namespace: "test", Client: opened.Client, Secret: opened.Secret}
	check := func() {
		t.Helper()
		if r := tlsCall(t, lead, endpoint, wire.HeartbeatPath, request); r.Error() != nil {
			t.Fatalf("valid heartbeat: %+v", r)
		}
		if r := tlsCall(t, worker, endpoint, wire.HeartbeatPath, request); r.Code != wire.Expired {
			t.Fatalf("foreign heartbeat admitted: %+v", r)
		}
		operation := request
		operation.Kind = "reserve_ids"
		operation.ReserveCount = 1
		operation.Sequence = 1
		if r := tlsCall(t, worker, endpoint, wire.OperationPath, operation); r.Code != wire.Expired {
			t.Fatalf("foreign operation admitted: %+v", r)
		}
		req, _ := http.NewRequest(http.MethodGet, endpoint+wire.EventsPath, nil)
		req.Header.Set("X-Zenloop-Protocol", strconv.Itoa(wire.ProtocolVersion))
		req.Header.Set("X-Zenloop-Client", opened.Client)
		req.Header.Set("X-Zenloop-Namespace", "test")
		req.Header.Set("Authorization", "Bearer "+opened.Secret)
		result, err := worker.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer result.Body.Close()
		var event wire.Notification
		if err = json.NewDecoder(result.Body).Decode(&event); err != nil {
			t.Fatal(err)
		}
		if event.Code != wire.Expired || event.Ready {
			t.Fatalf("foreign notifications leaked: %+v", event)
		}
	}
	check()
	g.cfg.ListenAddress = g.server.Addr().String()
	g.stop(t)
	g.start(t)
	check()
	for i, kind := range []string{"host_queues", "begin_host_delete"} {
		operation := request
		operation.Sequence = uint64(i + 1)
		operation.Kind = kind
		if result := tlsCall(t, lead, endpoint, wire.OperationPath, operation); !errors.Is(result.Error(), messaging.ErrDenied) {
			t.Fatalf("host operation %s admitted: %+v", kind, result)
		}
	}
}

func TestTLSConfigurationRejectsVerificationOverrides(t *testing.T) {
	serverTLS, _ := demoTLS(t)
	for _, kind := range []string{"client-config", "certificate", "connection", "peer", "insecure", "empty-certificate"} {
		t.Run(kind, func(t *testing.T) {
			candidate := serverTLS.Clone()
			switch kind {
			case "client-config":
				candidate.GetConfigForClient = func(*tls.ClientHelloInfo) (*tls.Config, error) { return serverTLS, nil }
			case "certificate":
				candidate.GetCertificate = func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return &serverTLS.Certificates[0], nil }
			case "connection":
				candidate.VerifyConnection = func(tls.ConnectionState) error { return nil }
			case "peer":
				candidate.VerifyPeerCertificate = func([][]byte, [][]*x509.Certificate) error { return nil }
			case "insecure":
				candidate.InsecureSkipVerify = true
			case "empty-certificate":
				candidate.Certificates = []tls.Certificate{{}}
			}
			base := t.TempDir()
			_, err := broker.Start(t.Context(), broker.Config{ListenAddress: "127.0.0.1:0", TLSConfig: candidate, AllowedClientIdentities: []string{"spiffe://zenloop.demo/workload/lead"}, Namespace: "test", DataDir: filepath.Join(base, "data"), ValkeyBinary: filepath.Join(base, "not-used"), Messaging: queueConfig(), MaxClients: 16, MaxPendingChannelOperations: 64})
			if !errors.Is(err, messaging.ErrInvalidArgument) {
				t.Fatalf("unsafe TLS config reached service startup: %v", err)
			}
		})
	}
}
