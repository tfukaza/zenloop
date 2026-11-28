package toolworker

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
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/tfukaza/zenloop/sdk/tool/builtin"
	"github.com/tfukaza/zenloop/sdk/toolworker/internal/wire"
	"github.com/tfukaza/zenloop/sdk/workspace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"io"
	"math/big"
	"net"
	"net/url"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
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
func TestRemotePlacementAndContext(t *testing.T) {
	var local, remote atomic.Int32
	worker := echoTool(func(c tool.Context, b json.RawMessage) (json.RawMessage, error) {
		remote.Add(1)
		if c.Agent != nil || c.Work != nil || c.Clients() != nil || c.Files == nil || c.IDs == nil || c.CallID == "" {
			t.Error("host capabilities or missing worker context")
		}
		if _, ok := c.Deadline(); !ok {
			t.Error("missing deadline")
		}
		return b, nil
	})
	endpoint, p := fixture(t, []tool.Tool{worker}, Limits{})
	localTool := echoTool(func(tool.Context, json.RawMessage) (json.RawMessage, error) {
		local.Add(1)
		return tool.Text("wrong"), nil
	})
	c := dial(t, endpoint, p.client, []tool.Tool{localTool})
	data, err := invoke(t, c, `{"text":"hello"}`)
	if err != nil || string(data) != `{"text":"hello"}` || local.Load() != 0 || remote.Load() != 1 {
		t.Fatalf("data=%v error=%v local=%d remote=%d", data, err, local.Load(), remote.Load())
	}
}

func TestAuthentication(t *testing.T) {
	for _, name := range []string{"missing certificate", "wrong client CA", "wrong server CA", "wrong hostname", "unauthorized URI", "server EKU", "worker URI client EKU"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int32
			candidate := echoTool(func(_ tool.Context, b json.RawMessage) (json.RawMessage, error) { calls.Add(1); return b, nil })
			endpoint, p := fixture(t, []tool.Tool{candidate}, Limits{})
			clientTLS := p.client.Clone()
			switch name {
			case "missing certificate":
				clientTLS.Certificates = nil
			case "wrong client CA":
				clientTLS.Certificates = certificates(t).client.Certificates
			case "wrong server CA":
				clientTLS.RootCAs = certificates(t).client.RootCAs
			case "wrong hostname":
				clientTLS.ServerName = "other.test"
			case "unauthorized URI":
				clientTLS.Certificates = []tls.Certificate{p.issue("spiffe://zenloop.test/other", false)}
			case "server EKU":
				clientTLS.Certificates = p.server.Certificates
			case "worker URI client EKU":
				clientTLS.Certificates = []tls.Certificate{p.issue("spiffe://zenloop.test/worker", false)}
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			c, err := Dial(ctx, ClientConfig{Endpoint: endpoint, TLS: clientTLS, Tools: []tool.Tool{candidate}})
			if err == nil {
				_ = c.Close(ctx)
				t.Fatal("unauthorized connection succeeded")
			}
			if calls.Load() != 0 {
				t.Fatal("unauthorized handler ran")
			}
		})
	}
}
func TestContractsAndSessionLifecycle(t *testing.T) {
	original := echoTool(func(_ tool.Context, b json.RawMessage) (json.RawMessage, error) { return b, nil })
	endpoint, p := fixture(t, []tool.Tool{original}, Limits{})
	wrong := echoTool(func(_ tool.Context, b json.RawMessage) (json.RawMessage, error) { return b, nil }).(testTool)
	wrong.spec.OutputSchema = map[string]any{"type": "object"}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if c, err := Dial(ctx, ClientConfig{Endpoint: endpoint, TLS: p.client, Tools: []tool.Tool{wrong}}); err == nil {
		_ = c.Close(ctx)
		t.Fatal("schema mismatch accepted")
	}
	c := dial(t, endpoint, p.client, []tool.Tool{original})
	if other, err := Dial(ctx, ClientConfig{Endpoint: endpoint, TLS: p.client, Tools: []tool.Tool{original}}); err == nil {
		_ = other.Close(ctx)
		t.Fatal("second session accepted")
	}
	if err := c.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err := c.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := invoke(t, c, `{"text":"closed"}`); err == nil {
		t.Fatal("closed proxy succeeded")
	}
	next := dial(t, endpoint, p.client, []tool.Tool{original})
	if _, err := invoke(t, next, `{"text":"next"}`); err != nil {
		t.Fatal(err)
	}
}
func TestPartialResultsAndHostMetadata(t *testing.T) {
	workerTool := echoTool(func(_ tool.Context, _ json.RawMessage) (json.RawMessage, error) {
		return tool.Text("partial"), fmt.Errorf("tool-specific failure")
	})
	endpoint, p := fixture(t, []tool.Tool{workerTool}, Limits{})
	local := workerTool.(testTool)
	var described atomic.Int32
	local.spec.DescriptionCallback = func(tool.DescriptionContext) (string, error) {
		described.Add(1)
		return "dynamic host description", nil
	}
	configured, err := tool.WithExecution(local, tool.ExecutionOptions{Mode: tool.ModelChoice})
	if err != nil {
		t.Fatal(err)
	}
	c := dial(t, endpoint, p.client, []tool.Tool{configured})
	registry, err := tool.NewRegistry(c.Tools())
	if err != nil {
		t.Fatal(err)
	}
	definitions, err := registry.ResolveDefinitions(tool.DescriptionContext{Context: t.Context()})
	if err != nil || len(definitions) != 1 || described.Load() != 1 {
		t.Fatalf("description callback: %v", err)
	}
	prepared, err := registry.PrepareCall(model.NewToolCall(model.ToolCallInput{Name: "echo", Arguments: json.RawMessage(`{"text":"value","background":true}`)}))
	if err != nil || !prepared.Background || bytes.Contains(prepared.Arguments, []byte("background")) {
		t.Fatalf("host scheduling lost: %+v %v", prepared, err)
	}
	data, err := prepared.Tool.Execute(tool.Context{Context: t.Context()}, prepared.Arguments)
	var toolErr *ToolError
	if string(data.Data) != `{"text":"partial"}` || !errors.As(err, &toolErr) || toolErr.Message != "tool-specific failure" {
		t.Fatalf("partial=%v err=%v", data, err)
	}
}
func TestRawValidationGrantsAndDuplicateIDs(t *testing.T) {
	var calls atomic.Int32
	worker := echoTool(func(_ tool.Context, b json.RawMessage) (json.RawMessage, error) { calls.Add(1); return b, nil })
	other := worker.(testTool)
	other.spec.Name = "other"
	endpoint, p := fixture(t, []tool.Tool{worker, other}, Limits{MaxExecutions: 3})
	c := dial(t, endpoint, p.client, []tool.Tool{worker})
	for _, bad := range []string{`{}`, `{"text":1}`, `{"text":"ok","extra":1}`, `[]`, `{"text":"x"} {}`, `{`} {
		_, err := c.rpc.Execute(t.Context(), &wire.ExecuteRequest{SessionId: c.session, ExecutionId: "bad-" + bad, Tool: "echo", Arguments: []byte(bad)})
		if status.Code(err) != codes.InvalidArgument {
			t.Errorf("args %v: %v", bad, err)
		}
	}
	_, err := c.rpc.Execute(t.Context(), &wire.ExecuteRequest{SessionId: c.session, ExecutionId: "ungranted", Tool: "other", Arguments: []byte(`{"text":"x"}`)})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("ungranted tool: %v", err)
	}
	for i := range 3 {
		id := fmt.Sprint(i)
		request := &wire.ExecuteRequest{SessionId: c.session, ExecutionId: id, Tool: "echo", Arguments: []byte(`{"text":"x"}`)}
		if _, err := c.rpc.Execute(t.Context(), request); err != nil {
			t.Fatal(err)
		}
		request.Arguments = []byte(`{"text":"changed"}`)
		if _, err := c.rpc.Execute(t.Context(), request); status.Code(err) != codes.AlreadyExists {
			t.Fatalf("duplicate: %v", err)
		}
		state, err := c.Execution(t.Context(), id)
		if err != nil || state.State != "succeeded" {
			t.Fatalf("status=%+v %v", state, err)
		}
	}
	_, err = c.rpc.Execute(t.Context(), &wire.ExecuteRequest{SessionId: c.session, ExecutionId: "over-cap", Tool: "echo", Arguments: []byte(`{"text":"x"}`)})
	if status.Code(err) != codes.ResourceExhausted || calls.Load() != 3 {
		t.Fatalf("cap calls=%d err=%v", calls.Load(), err)
	}
}
func TestConcurrencyCancellationAndCloseOwnership(t *testing.T) {
	entered := make(chan struct{}, 4)
	released := make(chan struct{})
	var releaseOnce sync.Once
	releaseAll := func() { releaseOnce.Do(func() { close(released) }) }
	defer releaseAll()
	exited := make(chan struct{}, 4)
	worker := echoTool(func(ctx tool.Context, b json.RawMessage) (json.RawMessage, error) {
		entered <- struct{}{}
		<-ctx.Done()
		<-released
		exited <- struct{}{}
		return nil, ctx.Err()
	})
	endpoint, p := fixture(t, []tool.Tool{worker}, Limits{})
	c := dial(t, endpoint, p.client, []tool.Tool{worker})
	errorsCh := make(chan error, 4)
	for i := range 4 {
		go func(i int) {
			_, err := c.rpc.Execute(t.Context(), &wire.ExecuteRequest{SessionId: c.session, ExecutionId: fmt.Sprint(i), Tool: "echo", Arguments: []byte(`{"text":"x"}`)})
			errorsCh <- err
		}(i)
	}
	for range 4 {
		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			t.Fatal("handler never entered")
		}
	}
	_, err := c.rpc.Execute(t.Context(), &wire.ExecuteRequest{SessionId: c.session, ExecutionId: "fifth", Tool: "echo", Arguments: []byte(`{"text":"x"}`)})
	if status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("concurrency cap: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := c.Close(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("close wait cancellation: %v", err)
	}
	// Calls deliberately remain alive after cancellation until the test releases them.
	blocked, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if next, err := Dial(blocked, ClientConfig{Endpoint: endpoint, TLS: p.client, Tools: []tool.Tool{worker}}); err == nil {
		_ = next.Close(blocked)
		t.Error("new session admitted before handlers joined")
	}
	releaseAll()
	for range 4 {
		select {
		case <-exited:
		case <-time.After(3 * time.Second):
			t.Fatal("handler did not finish")
		}
		<-errorsCh
	}
	cleanup, stop := context.WithTimeout(t.Context(), 3*time.Second)
	defer stop()
	if err := c.Close(cleanup); err != nil {
		t.Fatal(err)
	}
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
func TestHostRejectsAdversarialOutput(t *testing.T) {
	for _, data := range []string{`{"text":1}`, `{`, `{"text":"x"} {}`, strings.Repeat("x", (1<<20)+1)} {
		t.Run(fmt.Sprint(len(data)), func(t *testing.T) {
			p := certificates(t)
			endpoint := adversarialEndpoint(t, p, &adversary{data: []byte(data)})
			c := dial(t, endpoint, p.client, []tool.Tool{echoTool(func(tool.Context, json.RawMessage) (json.RawMessage, error) {
				t.Fatal("local implementation ran")
				return nil, nil
			})})
			if _, err := invoke(t, c, `{"text":"input"}`); err == nil {
				t.Fatal("adversarial output accepted")
			}
		})
	}
}
func TestUncertainMutationIsNotReplayed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mutations")
	var calls atomic.Int32
	worker := echoTool(func(_ tool.Context, b json.RawMessage) (json.RawMessage, error) {
		calls.Add(1)
		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		if _, err := f.WriteString("mutation\n"); err != nil {
			return nil, err
		}
		return b, nil
	})
	p := certificates(t)
	inner, err := NewServer(ServerConfig{TLS: p.server, AllowedClients: []string{"spiffe://zenloop.test/app"}, Workspace: t.TempDir(), Tools: []tool.Tool{worker}})
	if err != nil {
		t.Fatal(err)
	}
	endpoint := adversarialEndpoint(t, p, &lostResponse{ToolWorkerServer: &rpcServer{server: inner}})
	c := dial(t, endpoint, p.client, []tool.Tool{worker})
	_, err = invoke(t, c, `{"text":"mutation"}`)
	var unknown *InvocationError
	if !errors.As(err, &unknown) || !unknown.OutcomeUnknown || unknown.ExecutionID == "" {
		t.Fatalf("missing uncertain outcome: %v", err)
	}
	state, err := c.Execution(t.Context(), unknown.ExecutionID)
	if err != nil || state.State != "succeeded" {
		t.Fatalf("status=%+v %v", state, err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "mutation\n" || calls.Load() != 1 {
		t.Fatalf("replayed mutation %v count=%d err=%v", data, calls.Load(), err)
	}
}

type lostResponse struct{ wire.ToolWorkerServer }

func (s *lostResponse) Execute(ctx context.Context, r *wire.ExecuteRequest) (*wire.ExecuteResponse, error) {
	_, err := s.ToolWorkerServer.Execute(ctx, r)
	if err != nil {
		return nil, err
	}
	return nil, status.Error(codes.Unavailable, "response lost after execution")
}

func TestPayloadBoundariesAndDeadline(t *testing.T) {
	t.Run("arguments and output", func(t *testing.T) {
		var calls atomic.Int32
		worker := echoTool(func(_ tool.Context, b json.RawMessage) (json.RawMessage, error) { calls.Add(1); return b, nil })
		endpoint, p := fixture(t, []tool.Tool{worker}, Limits{})
		c := dial(t, endpoint, p.client, []tool.Tool{worker})
		raw := []byte(`{"text":"` + strings.Repeat("x", (1<<20)-11) + `"}`)
		if len(raw) != 1<<20 {
			t.Fatal("fixture size incorrect")
		}
		response, err := c.rpc.Execute(t.Context(), &wire.ExecuteRequest{SessionId: c.session, ExecutionId: "exact", Tool: "echo", Arguments: raw})
		var result tool.Result
		decodeErr := json.Unmarshal(response.GetData(), &result)
		if err != nil || decodeErr != nil || !bytes.Equal(result.Data, raw) {
			t.Fatalf("exact boundary: %v", err)
		}
		raw = append(raw, ' ')
		if _, err := c.rpc.Execute(t.Context(), &wire.ExecuteRequest{SessionId: c.session, ExecutionId: "over", Tool: "echo", Arguments: raw}); status.Code(err) != codes.ResourceExhausted {
			t.Fatalf("over boundary: %v", err)
		}
		if calls.Load() != 1 {
			t.Fatalf("oversized handler entered %d", calls.Load())
		}
	})
	t.Run("oversized output", func(t *testing.T) {
		var effects atomic.Int32
		worker := echoTool(func(_ tool.Context, _ json.RawMessage) (json.RawMessage, error) {
			effects.Add(1)
			return tool.Text(strings.Repeat("x", 1<<20)), nil
		})
		endpoint, p := fixture(t, []tool.Tool{worker}, Limits{})
		c := dial(t, endpoint, p.client, []tool.Tool{worker})
		if _, err := invoke(t, c, `{"text":"small"}`); status.Code(errors.Unwrap(err)) != codes.ResourceExhausted {
			t.Fatalf("oversized result: %v", err)
		} else {
			var unknown *InvocationError
			if !errors.As(err, &unknown) || !unknown.OutcomeUnknown || effects.Load() != 1 {
				t.Fatalf("mutation outcome=%v effects=%d", err, effects.Load())
			}
		}
	})
	t.Run("deadline releases capacity", func(t *testing.T) {
		var calls atomic.Int32
		worker := echoTool(func(ctx tool.Context, _ json.RawMessage) (json.RawMessage, error) {
			calls.Add(1)
			<-ctx.Done()
			return nil, ctx.Err()
		})
		endpoint, p := fixture(t, []tool.Tool{worker}, Limits{ExecutionTimeout: 30 * time.Millisecond, MaxConcurrentExecutions: 1})
		c := dial(t, endpoint, p.client, []tool.Tool{worker})
		for _, id := range []string{"deadline-first", "deadline-next"} {
			_, err := c.rpc.Execute(t.Context(), &wire.ExecuteRequest{SessionId: c.session, ExecutionId: id, Tool: "echo", Arguments: []byte(`{"text":"x"}`)})
			if status.Code(err) != codes.DeadlineExceeded {
				t.Fatalf("%v must enter handler and time out: %v", id, err)
			}
			state, err := c.Execution(t.Context(), id)
			if err != nil || state.State != "canceled" {
				t.Fatalf("%v not terminal: %+v %v", id, state, err)
			}
		}
		if calls.Load() != 2 {
			t.Fatalf("capacity not reused; handler entries=%d", calls.Load())
		}
	})
}
func TestToolSnapshots(t *testing.T) {
	worker := echoTool(func(_ tool.Context, b json.RawMessage) (json.RawMessage, error) { return b, nil })
	local := worker.(testTool)
	local.spec.Parameters = tool.TextSchema()
	local.spec.OutputSchema = tool.TextSchema()
	tools := []tool.Tool{local}
	endpoint, p := fixture(t, []tool.Tool{worker}, Limits{})
	c := dial(t, endpoint, p.client, tools)
	tools[0] = nil
	local.spec.Parameters["type"] = "array"
	local.spec.OutputSchema["type"] = "array"
	returned := c.Tools()
	returned[0] = nil
	definition := c.Tools()[0].Definition()
	definition.Parameters["type"] = "array"
	if data, err := invoke(t, c, `{"text":"snapshot"}`); err != nil || string(data) != `{"text":"snapshot"}` {
		t.Fatalf("mutated binding %v %v", data, err)
	}
}
func TestDefaultLimits(t *testing.T) {
	l, err := (Limits{}).resolve()
	if err != nil || l.MaxConcurrentExecutions != 4 || l.MaxExecutions != 4096 || l.ExecutionTimeout != 2*time.Minute {
		t.Fatalf("defaults %+v %v", l, err)
	}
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
func TestAuthorizedIdentityCannotControlAnotherSession(t *testing.T) {
	worker := echoTool(func(_ tool.Context, b json.RawMessage) (json.RawMessage, error) { return b, nil })
	p := certificates(t)
	s, err := NewServer(ServerConfig{TLS: p.server, AllowedClients: []string{"spiffe://zenloop.test/app", "spiffe://zenloop.test/other"}, Workspace: t.TempDir(), Tools: []tool.Tool{worker}})
	if err != nil {
		t.Fatal(err)
	}
	endpoint, _ := startServer(t, s, "127.0.0.1:0")
	c := dial(t, endpoint, p.client, []tool.Tool{worker})
	tc := p.client.Clone()
	tc.Certificates = []tls.Certificate{p.issue("spiffe://zenloop.test/other", false)}
	connection, err := grpc.NewClient(endpoint, grpc.WithTransportCredentials(credentials.NewTLS(tc)))
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	rpc := wire.NewToolWorkerClient(connection)
	_, err = rpc.Execute(t.Context(), &wire.ExecuteRequest{SessionId: c.session, ExecutionId: "foreign", Tool: "echo", Arguments: []byte(`{"text":"x"}`)})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("foreign execution: %v", err)
	}
	_, err = rpc.GetExecution(t.Context(), &wire.GetExecutionRequest{SessionId: c.session, ExecutionId: "foreign"})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("foreign inspection: %v", err)
	}
	_, err = rpc.CloseSession(t.Context(), &wire.CloseSessionRequest{SessionId: c.session})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("foreign close: %v", err)
	}
	if _, err := invoke(t, c, `{"text":"owner still active"}`); err != nil {
		t.Fatal(err)
	}
}
func TestWorkerRestartDoesNotRecreateSession(t *testing.T) {
	var calls atomic.Int32
	worker := echoTool(func(_ tool.Context, b json.RawMessage) (json.RawMessage, error) { calls.Add(1); return b, nil })
	p := certificates(t)
	config := ServerConfig{TLS: p.server, AllowedClients: []string{"spiffe://zenloop.test/app"}, Workspace: t.TempDir(), Tools: []tool.Tool{worker}}
	first, err := NewServer(config)
	if err != nil {
		t.Fatal(err)
	}
	endpoint, stop := startServer(t, first, "127.0.0.1:0")
	c := dial(t, endpoint, p.client, []tool.Tool{worker})
	if _, err := invoke(t, c, `{"text":"first"}`); err != nil {
		t.Fatal(err)
	}
	stop()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for state := c.conn.GetState(); state == connectivity.Ready; state = c.conn.GetState() {
		if !c.conn.WaitForStateChange(ctx, state) {
			t.Fatal("old worker transport did not disconnect")
		}
	}
	next, err := NewServer(config)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = startServer(t, next, endpoint)
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 3*time.Second)
		defer stop()
		_ = c.Close(cleanup)
	})
	if _, err := healthpb.NewHealthClient(c.conn).Check(ctx, &healthpb.HealthCheckRequest{}, grpc.WaitForReady(true)); err != nil {
		t.Fatal(err)
	}
	_, err = invoke(t, c, `{"text":"must not run"}`)
	var executionErr *InvocationError
	if !errors.As(err, &executionErr) || status.Code(executionErr.Err) != codes.NotFound || calls.Load() != 1 {
		t.Fatalf("restart replay count=%d error=%v", calls.Load(), err)
	}
	if err := c.Close(ctx); err != nil {
		t.Fatal(err)
	}
}
func TestServeListenerFailureCancelsAndJoinsActiveCalls(t *testing.T) {
	entered := make(chan struct{})
	exited := make(chan struct{})
	worker := echoTool(func(ctx tool.Context, _ json.RawMessage) (json.RawMessage, error) {
		close(entered)
		<-ctx.Done()
		close(exited)
		return nil, ctx.Err()
	})
	p := certificates(t)
	s, err := NewServer(ServerConfig{TLS: p.server, AllowedClients: []string{"spiffe://zenloop.test/app"}, Workspace: t.TempDir(), Tools: []tool.Tool{worker}})
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.Serve(ctx, listener) }()
	startup, stop := context.WithTimeout(t.Context(), 3*time.Second)
	defer stop()
	c, err := Dial(startup, ClientConfig{Endpoint: listener.Addr().String(), TLS: p.client, Tools: []tool.Tool{worker}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.conn.Close()
	result := make(chan error, 1)
	go func() {
		_, err := c.rpc.Execute(startup, &wire.ExecuteRequest{SessionId: c.session, ExecutionId: "blocked", Tool: "echo", Arguments: []byte(`{"text":"x"}`)})
		result <- err
	}()
	select {
	case <-entered:
	case <-startup.Done():
		t.Fatal("handler not entered")
	}
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil {
			t.Error("listener failure lost")
		}
	case <-startup.Done():
		t.Fatal("Serve did not return")
	}
	select {
	case <-exited:
	default:
		t.Fatal("Serve returned before active handler joined")
	}
	select {
	case <-result:
	case <-startup.Done():
		t.Fatal("client RPC connection leaked")
	}
}
func TestEmptyAndNonUTF8ToolErrors(t *testing.T) {
	for _, message := range []string{"", strings.Repeat("日", 2000), "invalid\xfftext"} {
		t.Run(fmt.Sprint(len(message)), func(t *testing.T) {
			worker := echoTool(func(_ tool.Context, _ json.RawMessage) (json.RawMessage, error) {
				return tool.Text("partial"), errors.New(message)
			})
			endpoint, p := fixture(t, []tool.Tool{worker}, Limits{})
			c := dial(t, endpoint, p.client, []tool.Tool{worker})
			data, err := invoke(t, c, `{"text":"input"}`)
			var toolErr *ToolError
			if !errors.As(err, &toolErr) || string(data) != `{"text":"partial"}` || !utf8.ValidString(toolErr.Message) || len(toolErr.Message) > 4096 {
				t.Fatalf("partial=%v err=%v", data, err)
			}
		})
	}
}
func TestBuiltinToolsHaveDirectAndRemoteParity(t *testing.T) {
	tools := []tool.Tool{builtin.ReadFile{}, builtin.WriteFile{}, builtin.Shell{}}
	endpoint, p := fixture(t, tools, Limits{})
	c := dial(t, endpoint, p.client, tools)
	directFiles, err := workspace.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer directFiles.Close()
	direct, err := tool.NewRegistry(tools)
	if err != nil {
		t.Fatal(err)
	}
	remote, err := tool.NewRegistry(c.Tools())
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct{ name, args string }{
		{"write", `{"path":"note.txt","content":"head\\n"}`},
		{"bash", `{"command":"printf tail >> note.txt; printf shell-output"}`},
		{"read", `{"path":"note.txt"}`},
	} {
		call := model.NewToolCall(model.ToolCallInput{Name: step.name, Arguments: json.RawMessage(step.args)})
		a, err := direct.Invoke(tool.Context{Context: t.Context(), Files: directFiles}, call)
		if err != nil {
			t.Fatal(err)
		}
		b, err := remote.Invoke(tool.Context{Context: t.Context()}, call)
		if err != nil {
			t.Fatal(err)
		}
		var left, right any
		if err := json.Unmarshal(a.Data, &left); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b.Data, &right); err != nil {
			t.Fatal(err)
		}
		canonicalA, _ := json.Marshal(left)
		canonicalB, _ := json.Marshal(right)
		if !bytes.Equal(canonicalA, canonicalB) {
			t.Fatalf("%v direct=%v remote=%v", step.name, a, b)
		}
	}
}

func forwardingEndpoint(t *testing.T, backend string) (string, func()) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	connections := map[net.Conn]bool{}
	var wg sync.WaitGroup
	drop := func() {
		mu.Lock()
		defer mu.Unlock()
		for c := range connections {
			_ = c.Close()
		}
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			front, err := listener.Accept()
			if err != nil {
				return
			}
			back, err := net.DialTimeout("tcp", backend, time.Second)
			if err != nil {
				_ = front.Close()
				continue
			}
			mu.Lock()
			connections[front] = true
			connections[back] = true
			mu.Unlock()
			wg.Add(2)
			copyConnection := func(dst, src net.Conn) {
				defer wg.Done()
				_, _ = io.Copy(dst, src)
				_ = dst.Close()
				_ = src.Close()
				mu.Lock()
				delete(connections, dst)
				delete(connections, src)
				mu.Unlock()
			}
			go copyConnection(front, back)
			go copyConnection(back, front)
		}
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		drop()
		done := make(chan struct{})
		go func() { wg.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("forwarder leaked")
		}
	})
	return listener.Addr().String(), drop
}
func TestTransportDisconnectAfterMutation(t *testing.T) {
	mutated := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseAll := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseAll()
	path := filepath.Join(t.TempDir(), "effects")
	var effects atomic.Int32
	worker := echoTool(func(_ tool.Context, b json.RawMessage) (json.RawMessage, error) {
		effects.Add(1)
		f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
		if err != nil {
			return nil, err
		}
		_, err = f.WriteString("one mutation\n")
		_ = f.Close()
		if err != nil {
			return nil, err
		}
		close(mutated)
		<-release
		return b, nil
	})
	endpoint, p := fixture(t, []tool.Tool{worker}, Limits{})
	proxy, drop := forwardingEndpoint(t, endpoint)
	c := dial(t, proxy, p.client, []tool.Tool{worker})
	outcome := make(chan error, 1)
	go func() {
		registry, err := tool.NewRegistry(c.Tools())
		if err != nil {
			outcome <- err
			return
		}
		_, err = registry.Invoke(tool.Context{Context: t.Context()}, model.NewToolCall(model.ToolCallInput{Name: "echo", Arguments: json.RawMessage(`{"text":"mutation"}`)}))
		outcome <- err
	}()
	select {
	case <-mutated:
	case <-time.After(3 * time.Second):
		t.Fatal("mutation never executed")
	}
	drop()
	releaseAll()
	var callErr error
	select {
	case callErr = <-outcome:
	case <-time.After(3 * time.Second):
		t.Fatal("disconnected call never returned")
	}
	var unknown *InvocationError
	if !errors.As(callErr, &unknown) || !unknown.OutcomeUnknown {
		t.Fatalf("disconnect outcome: %v", callErr)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, err := healthpb.NewHealthClient(c.conn).Check(ctx, &healthpb.HealthCheckRequest{}, grpc.WaitForReady(true)); err != nil {
		t.Fatal(err)
	}
	state, err := c.Execution(ctx, unknown.ExecutionID)
	if err != nil || (state.State != "succeeded" && state.State != "canceled") {
		t.Fatalf("status=%+v err=%v", state, err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "one mutation\n" || effects.Load() != 1 {
		t.Fatalf("effects=%d content=%v error=%v", effects.Load(), data, err)
	}
	if err := c.Close(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestConcurrentDuplicateNeverEntersHandlerTwice(t *testing.T) {
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	worker := echoTool(func(_ tool.Context, b json.RawMessage) (json.RawMessage, error) {
		entered <- struct{}{}
		<-release
		return b, nil
	})
	endpoint, p := fixture(t, []tool.Tool{worker}, Limits{})
	c := dial(t, endpoint, p.client, []tool.Tool{worker})
	request := &wire.ExecuteRequest{SessionId: c.session, ExecutionId: "concurrent", Tool: "echo", Arguments: []byte(`{"text":"first"}`)}
	done := make(chan error, 1)
	go func() { _, err := c.rpc.Execute(t.Context(), request); done <- err }()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("first invocation not entered")
	}
	duplicate := &wire.ExecuteRequest{SessionId: c.session, ExecutionId: "concurrent", Tool: "echo", Arguments: []byte(`{"text":"different"}`)}
	if _, err := c.rpc.Execute(t.Context(), duplicate); status.Code(err) != codes.AlreadyExists {
		t.Fatalf("in-flight duplicate %v", err)
	}
	unblock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
		t.Fatal("duplicate handler entered")
	default:
	}
}
func TestRemoteShellCancellationClosesChildProcessDescriptors(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	tools := []tool.Tool{builtin.Shell{}}
	endpoint, p := fixture(t, tools, Limits{})
	c := dial(t, endpoint, p.client, tools)
	_, port, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	command := "bash -c " + strconv.Quote("exec 3>/dev/tcp/127.0.0.1/"+port+"; printf ready >&3; sleep 60") + " & wait"
	arguments, err := json.Marshal(builtin.ShellInput{Command: command})
	if err != nil {
		t.Fatal(err)
	}
	registry, err := tool.NewRegistry(c.Tools())
	if err != nil {
		t.Fatal(err)
	}
	callCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := registry.Invoke(tool.Context{Context: callCtx}, model.NewToolCall(model.ToolCallInput{Name: "bash", Arguments: arguments}))
		done <- err
	}()
	if err := listener.(*net.TCPListener).SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	child, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer child.Close()
	if err := child.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	ready := make([]byte, 5)
	if _, err := io.ReadFull(child, ready); err != nil || string(ready) != "ready" {
		t.Fatalf("child readiness %q %v", ready, err)
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancel result: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("shell did not stop")
	}
	if _, err := child.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("child descriptor remained live after cancellation: %v", err)
	}
}

func TestContractInputMissingToolAndMapCanonicalization(t *testing.T) {
	worker := echoTool(func(_ tool.Context, b json.RawMessage) (json.RawMessage, error) { return b, nil })
	for _, name := range []string{"input mismatch", "missing tool", "reordered schema keys"} {
		t.Run(name, func(t *testing.T) {
			local := echoTool(func(_ tool.Context, b json.RawMessage) (json.RawMessage, error) {
				t.Error("local implementation executed")
				return b, nil
			}).(testTool)
			switch name {
			case "input mismatch":
				local.spec.Parameters = map[string]any{"type": "object", "properties": map[string]any{"text": map[string]any{"type": "string"}}}
			case "missing tool":
				local.spec.Name = "missing"
			case "reordered schema keys":
				var parameters map[string]any
				if err := json.Unmarshal([]byte(`{"additionalProperties":false,"required":["text"],"properties":{"text":{"type":"string"}},"type":"object"}`), &parameters); err != nil {
					t.Fatal(err)
				}
				local.spec.Parameters = parameters
			}
			endpoint, p := fixture(t, []tool.Tool{worker}, Limits{})
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			c, err := Dial(ctx, ClientConfig{Endpoint: endpoint, TLS: p.client, Tools: []tool.Tool{local}})
			if name == "reordered schema keys" {
				if err != nil {
					t.Fatal(err)
				}
				if _, err := invoke(t, c, `{"text":"agreed"}`); err != nil {
					t.Fatal(err)
				}
				if err := c.Close(ctx); err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil {
				_ = c.Close(ctx)
				t.Fatalf("%v accepted", name)
			}
			// Rejection must leave the worker available for a valid contract.
			good := dial(t, endpoint, p.client, []tool.Tool{worker})
			if _, err := invoke(t, good, `{"text":"still available"}`); err != nil {
				t.Fatal(err)
			}
		})
	}
}
func TestHostOutgoingMetadataDoesNotCrossToolBoundary(t *testing.T) {
	worker := echoTool(func(ctx tool.Context, b json.RawMessage) (json.RawMessage, error) {
		m, _ := metadata.FromIncomingContext(ctx.Context)
		if len(m.Get("authorization")) != 0 {
			t.Error("host authorization metadata crossed boundary")
		}
		return b, nil
	})
	endpoint, p := fixture(t, []tool.Tool{worker}, Limits{})
	hostCtx := metadata.AppendToOutgoingContext(t.Context(), "authorization", "host-only-secret")
	startup, cancel := context.WithTimeout(hostCtx, 3*time.Second)
	defer cancel()
	c, err := Dial(startup, ClientConfig{Endpoint: endpoint, TLS: p.client, Tools: []tool.Tool{worker}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = c.Close(ctx)
	}()
	registry, err := tool.NewRegistry(c.Tools())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Invoke(tool.Context{Context: hostCtx}, model.NewToolCall(model.ToolCallInput{Name: "echo", Arguments: json.RawMessage(`{"text":"safe"}`)})); err != nil {
		t.Fatal(err)
	}
}

func TestAuthenticatedWorkerScopesApplyToEachCaller(t *testing.T) {
	pki := certificates(t)
	dir := t.TempDir()
	for _, name := range []string{"alpha", "beta"} {
		if err := os.WriteFile(filepath.Join(dir, name+".md"), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	read := builtin.ReadFile{}
	tools := []tool.Tool{read}
	server, err := NewServer(ServerConfig{
		TLS: pki.server, AllowedClients: []string{"spiffe://zenloop.test/app"},
		Workspace: dir, Tools: tools, ScopedTools: []string{"read"},
	})
	if err != nil {
		t.Fatal(err)
	}
	addr, stop := startServer(t, server, "127.0.0.1:0")
	t.Cleanup(stop)
	client, err := Dial(t.Context(), ClientConfig{Endpoint: addr, TLS: pki.client, Tools: tools, ScopedTools: []string{"read"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close(context.Background()) })
	registry, err := tool.NewRegistry(client.Tools())
	if err != nil {
		t.Fatal(err)
	}
	files, err := workspace.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = files.Close() })
	readFile := func(view *workspace.FS, name string) (tool.Result, error) {
		args, _ := json.Marshal(map[string]string{"path": name + ".md"})
		return registry.Invoke(tool.Context{Context: t.Context(), Files: view}, model.NewToolCall(model.ToolCallInput{Name: "read", Arguments: args}))
	}
	for i, name := range []string{"alpha", "beta"} {
		other := []string{"beta", "alpha"}[i]
		view := files.Scoped(workspace.Scope{Revision: uint64(i + 1), Rules: []workspace.Rule{{Path: name + ".md", Read: true}, {Path: other + ".md"}}})
		if result, err := readFile(view, name); err != nil || !strings.Contains(string(result.Data), name) {
			t.Fatalf("assigned %s: %s, %v", name, result.Data, err)
		}
		if _, err := readFile(view, other); err == nil {
			t.Fatalf("unassigned %s was readable", other)
		}
	}
	if _, err := readFile(files, "alpha"); err == nil {
		t.Fatal("unscoped client read succeeded")
	}
	_, err = client.rpc.Execute(t.Context(), &wire.ExecuteRequest{SessionId: client.session, ExecutionId: "missing-scope", Tool: "read", Arguments: []byte(`{"path":"alpha.md"}`)})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("worker missing-scope result: %v", err)
	}
}
