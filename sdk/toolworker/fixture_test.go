package toolworker

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"math/big"
	"net"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/toolworker/internal/wire"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
)

type testTool struct {
	run  func(tool.Context, json.RawMessage) (json.RawMessage, error)
	spec tool.Definition
}

func (t testTool) Definition() tool.Definition { return t.spec }

func (t testTool) Execute(c tool.Context, b json.RawMessage) (tool.Result, error) {
	data, err := t.executeObject(c, b)
	return tool.Result{Data: data}, err
}

func (t testTool) executeObject(c tool.Context, b json.RawMessage) (json.RawMessage, error) {
	return t.run(c, b)
}

func echoTool(run func(tool.Context, json.RawMessage) (json.RawMessage, error)) tool.Tool {
	return testTool{run, tool.Definition{Name: "echo", Description: "Echo text", Parameters: tool.TextSchema(), OutputSchema: tool.TextSchema()}}
}

type testPKI struct {
	server, client *tls.Config
	issue          func(string, bool) tls.Certificate
}

func certificates(t *testing.T) testPKI {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test CA"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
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
	issue := func(identity string, server bool) tls.Certificate {
		k, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if e != nil {
			t.Fatal(e)
		}
		serial, e := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 100))
		if e != nil {
			t.Fatal(e)
		}
		leaf := &x509.Certificate{SerialNumber: serial, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature}
		u, _ := url.Parse(identity)
		leaf.URIs = []*url.URL{u}
		if server {
			leaf.DNSNames = []string{"tool-worker.test"}
			leaf.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
		} else {
			leaf.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
		}
		b, e := x509.CreateCertificate(rand.Reader, leaf, ca, &k.PublicKey, key)
		if e != nil {
			t.Fatal(e)
		}
		return tls.Certificate{Certificate: [][]byte{b}, PrivateKey: k}
	}
	return testPKI{&tls.Config{Certificates: []tls.Certificate{issue("spiffe://zenloop.test/worker", true)}, ClientCAs: roots}, &tls.Config{RootCAs: roots, ServerName: "tool-worker.test", Certificates: []tls.Certificate{issue("spiffe://zenloop.test/app", false)}}, issue}
}

func fixture(t *testing.T, tools []tool.Tool, limits Limits) (string, testPKI) {
	t.Helper()
	p := certificates(t)
	s, err := NewServer(ServerConfig{TLS: p.server, AllowedClients: []string{"spiffe://zenloop.test/app"}, Workspace: t.TempDir(), Tools: tools, Limits: limits})
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Serve(ctx, l) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("worker did not stop")
		}
	})
	return l.Addr().String(), p
}

func dial(t *testing.T, endpoint string, tlsConfig *tls.Config, tools []tool.Tool) *Client {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	c, err := Dial(ctx, ClientConfig{Endpoint: endpoint, TLS: tlsConfig, Tools: tools})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := c.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	return c
}

func invoke(t *testing.T, c *Client, args string) (json.RawMessage, error) {
	t.Helper()
	r, e := tool.NewRegistry(c.Tools())
	if e != nil {
		t.Fatal(e)
	}
	value, err := r.Invoke(tool.Context{Context: t.Context()}, model.NewToolCall(model.ToolCallInput{Name: "echo", Arguments: json.RawMessage(args)}))
	return value.Data, err
}

type adversary struct {
	wire.UnimplementedToolWorkerServer
	data    []byte
	execute func(context.Context, *wire.ExecuteRequest) (*wire.ExecuteResponse, error)
}

func (a *adversary) OpenSession(ctx context.Context, _ *wire.OpenSessionRequest) (*wire.OpenSessionResponse, error) {
	_ = grpc.SetHeader(ctx, metadata.Pairs("zenloop-max-payload", "1048576"))
	return &wire.OpenSessionResponse{SessionId: "adversarial-session"}, nil
}

func (a *adversary) Execute(ctx context.Context, r *wire.ExecuteRequest) (*wire.ExecuteResponse, error) {
	if a.execute != nil {
		return a.execute(ctx, r)
	}
	return &wire.ExecuteResponse{Data: a.data}, nil
}

func (a *adversary) CloseSession(context.Context, *wire.CloseSessionRequest) (*wire.CloseSessionResponse, error) {
	return &wire.CloseSessionResponse{}, nil
}

func adversarialEndpoint(t *testing.T, p testPKI, a wire.ToolWorkerServer) string {
	t.Helper()
	tc := p.server.Clone()
	tc.ClientAuth = tls.RequireAndVerifyClientCert
	server := grpc.NewServer(grpc.Creds(credentials.NewTLS(tc)))
	wire.RegisterToolWorkerServer(server, a)
	h := health.NewServer()
	h.SetServingStatus("", healthpb.HealthCheckResponse_SERVING)
	healthpb.RegisterHealthServer(server, h)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	t.Cleanup(func() { server.Stop(); <-done })
	return listener.Addr().String()
}

func startServer(t *testing.T, s *Server, address string) (string, func()) {
	t.Helper()
	l, err := net.Listen("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = s.Serve(ctx, l) }()
	var once sync.Once
	stop := func() {
		once.Do(cancel)
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("server failed to stop")
		}
	}
	t.Cleanup(stop)
	return l.Addr().String(), stop
}
