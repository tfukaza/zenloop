package toolworker

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	filetools "github.com/tfukaza/zenloop/sdk/tool/files"
	"github.com/tfukaza/zenloop/sdk/toolworker/internal/wire"
	"github.com/tfukaza/zenloop/sdk/workspace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"
)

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

func TestOpenSessionRequiresV1(t *testing.T) {
	worker := echoTool(func(_ tool.Context, b json.RawMessage) (json.RawMessage, error) { return b, nil })
	endpoint, p := fixture(t, []tool.Tool{worker}, Limits{})
	hash, err := fingerprint(worker)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := grpc.NewClient(endpoint, grpc.WithTransportCredentials(credentials.NewTLS(p.client)))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	rpc := wire.NewToolWorkerClient(conn)
	contracts := []*wire.Contract{{Name: "echo", Fingerprint: hash}}
	for _, version := range []uint32{0, 3} {
		opened, err := rpc.OpenSession(ctx, &wire.OpenSessionRequest{Protocol: version, Tools: contracts})
		if status.Code(err) != codes.FailedPrecondition || opened.GetSessionId() != "" {
			t.Fatalf("protocol %d: session %v, error %v", version, opened, err)
		}
	}
	opened, err := rpc.OpenSession(ctx, &wire.OpenSessionRequest{Protocol: 1, Tools: contracts})
	if err != nil || opened.GetSessionId() == "" {
		t.Fatalf("v1 session: %v, error %v", opened, err)
	}
	if _, err := rpc.CloseSession(ctx, &wire.CloseSessionRequest{SessionId: opened.GetSessionId()}); err != nil {
		t.Fatal(err)
	}
}

func TestToolSnapshots(t *testing.T) {
	worker := echoTool(func(_ tool.Context, b json.RawMessage) (json.RawMessage, error) { return b, nil })
	tools := []tool.Tool{worker}
	endpoint, p := fixture(t, []tool.Tool{worker}, Limits{})
	c := dial(t, endpoint, p.client, tools)
	tools[0] = nil
	returned := c.Tools()
	returned[0] = nil
	if data, err := invoke(t, c, `{"text":"snapshot"}`); err != nil || string(data) != `{"text":"snapshot"}` {
		t.Fatalf("mutated binding %v %v", data, err)
	}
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

func TestAuthenticatedWorkerScopesApplyToEachCaller(t *testing.T) {
	pki := certificates(t)
	dir := t.TempDir()
	for _, name := range []string{"alpha", "beta"} {
		if err := os.WriteFile(filepath.Join(dir, name+".md"), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	read := filetools.ReadFile{}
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
