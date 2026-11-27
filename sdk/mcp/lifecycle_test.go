package mcp_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	protocol "github.com/modelcontextprotocol/go-sdk/mcp"
	zenmcp "github.com/tfukaza/zenloop/sdk/mcp"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

func TestCancellationDoesNotReplayCallOrCloseSiblingSession(t *testing.T) {
	s := protocol.NewServer(&protocol.Implementation{Name: "fixture", Version: "1"}, nil)
	entered, stopped := make(chan struct{}), make(chan struct{})
	var count atomic.Int32
	s.AddTool(&protocol.Tool{Name: "block", InputSchema: map[string]any{"type": "object"}}, func(ctx context.Context, _ *protocol.CallToolRequest) (*protocol.CallToolResult, error) {
		count.Add(1)
		close(entered)
		<-ctx.Done()
		close(stopped)
		return nil, ctx.Err()
	})
	s.AddTool(&protocol.Tool{Name: "echo", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *protocol.CallToolRequest) (*protocol.CallToolResult, error) {
		return &protocol.CallToolResult{Content: []protocol.Content{&protocol.TextContent{Text: "still connected"}}}, nil
	})
	server := localServer(t, s, "")
	client := connectLocal(t, map[string]zenmcp.ServerConfig{"alpha": {URL: server.URL}})
	registry, err := tool.NewRegistry(client.Tools())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := registry.Invoke(tool.Context{Context: ctx}, model.NewToolCall(model.ToolCallInput{Name: adapterName(t, client, "mcp__alpha__block"), Arguments: json.RawMessage(`{}`)}))
		done <- err
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("remote call never entered")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancel result: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("canceled call never returned")
	}
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("remote cancellation not forwarded")
	}
	if count.Load() != 1 {
		t.Fatalf("uncertain call replayed %d times", count.Load())
	}
	if _, err := invokeAdapter(t, client, "mcp__alpha__echo", `{}`); err != nil {
		t.Fatalf("cancellation closed shared connection: %v", err)
	}
}

func TestMCPStdioFixture(t *testing.T) {
	if os.Getenv("ZENLOOP_MCP_TEST_HELPER") != "1" {
		return
	}
	s := protocol.NewServer(&protocol.Implementation{Name: "stdio-fixture", Version: "1"}, nil)
	if countText := os.Getenv("ZENLOOP_MCP_TEST_TOOLS"); countText != "" {
		count, err := strconv.Atoi(countText)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		for i := 0; i < count; i++ {
			s.AddTool(&protocol.Tool{Name: fmt.Sprintf("fixture_%05d", i), Description: "Benchmark fixture tool", InputSchema: objectSchema()}, func(context.Context, *protocol.CallToolRequest) (*protocol.CallToolResult, error) {
				return &protocol.CallToolResult{Content: []protocol.Content{}}, nil
			})
		}
	} else {
		s.AddTool(&protocol.Tool{Name: "inspect", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *protocol.CallToolRequest) (*protocol.CallToolResult, error) {
			cwd, err := os.Getwd()
			if err != nil {
				return nil, err
			}
			return &protocol.CallToolResult{Content: []protocol.Content{&protocol.TextContent{Text: "inspect"}}, StructuredContent: map[string]any{"cwd": cwd, "token": os.Getenv("ZENLOOP_MCP_TEST_TOKEN")}}, nil
		})
	}
	fmt.Fprintln(os.Stderr, "stdio fixture diagnostics are not protocol messages")
	err := s.Run(context.Background(), &protocol.StdioTransport{})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	if file := os.Getenv("ZENLOOP_MCP_TEST_SHUTDOWN"); file != "" {
		if err := os.WriteFile(file, []byte("stopped"), 0600); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
	os.Exit(0)
}

func stdioConfig(t testing.TB) (zenmcp.ServerConfig, string) {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	marker := filepath.Join(dir, "shutdown")
	return zenmcp.ServerConfig{Command: executable, Args: []string{"-test.run=^TestMCPStdioFixture$"}, Cwd: dir, Env: map[string]string{"ZENLOOP_MCP_TEST_HELPER": "1", "GORACE": "atexit_sleep_ms=0", "ZENLOOP_MCP_TEST_TOKEN": "original", "ZENLOOP_MCP_TEST_SHUTDOWN": marker}}, marker
}

func TestStdioProcessUsesConfiguredCwdEnvAndClosesCleanly(t *testing.T) {
	cfg, marker := stdioConfig(t)
	client := connectLocal(t, map[string]zenmcp.ServerConfig{"local": cfg})
	cfg.Env["ZENLOOP_MCP_TEST_TOKEN"] = "MUTATED"
	cfg.Args[0] = "MUTATED"
	raw, err := invokeAdapter(t, client, "mcp__local__inspect", `{}`)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		StructuredContent struct{ Cwd, Token string } `json:"structuredContent"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	expectedCwd, err := filepath.EvalSymlinks(cfg.Cwd)
	if err != nil {
		t.Fatal(err)
	}
	if got.StructuredContent.Cwd != expectedCwd || got.StructuredContent.Token != "original" {
		t.Fatalf("process configuration changed: %s", raw)
	}
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(marker); err != nil || string(data) != "stopped" {
		t.Fatalf("owned server process did not exit: %q %v", data, err)
	}
	if err := client.Close(); err != nil {
		t.Fatalf("repeat close: %v", err)
	}
}

func TestPartialInitializationClosesAlreadyStartedServer(t *testing.T) {
	cfg, marker := stdioConfig(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	client, err := zenmcp.Connect(ctx, map[string]zenmcp.ServerConfig{"a-started": cfg, "z-invalid": {Command: filepath.Join(t.TempDir(), "missing-program")}})
	if err == nil || client != nil {
		if client != nil {
			_ = client.Close()
		}
		t.Fatalf("partial initialization succeeded: %v", err)
	}
	if data, err := os.ReadFile(marker); err != nil || string(data) != "stopped" {
		t.Fatalf("partial initialization leaked process: %q %v", data, err)
	}
}

func TestRedirectDoesNotForwardConfiguredCredentialsToAnotherOrigin(t *testing.T) {
	received := make(chan http.Header, 1)
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received <- r.Header.Clone()
		http.Error(w, "end fixture", http.StatusBadRequest)
	}))
	defer destination.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-MCP-Token") != "secret" || r.Header.Get("Authorization") != "Bearer secret" {
			t.Error("configured origin did not receive headers")
		}
		http.Redirect(w, r, destination.URL, http.StatusTemporaryRedirect)
	}))
	defer origin.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	client, err := zenmcp.Connect(ctx, map[string]zenmcp.ServerConfig{"redirect": {URL: origin.URL, Headers: map[string]string{"X-MCP-Token": "secret", "Authorization": "Bearer secret"}}})
	if client != nil {
		_ = client.Close()
	}
	if err == nil {
		t.Fatal("non-MCP redirect target initialized")
	}
	select {
	case headers := <-received:
		if headers.Get("X-MCP-Token") != "" || headers.Get("Authorization") != "" {
			t.Fatalf("configured credentials leaked across origin: %v", headers)
		}
	default:
		t.Fatal("fixture redirect was not followed")
	}
}

func TestInputRequiredFailsHeadlesslyWithoutRetry(t *testing.T) {
	var count atomic.Int32
	s := protocol.NewServer(&protocol.Implementation{Name: "fixture", Version: "1"}, nil)
	s.AddTool(&protocol.Tool{Name: "ask", InputSchema: map[string]any{"type": "object"}}, func(_ context.Context, r *protocol.CallToolRequest) (*protocol.CallToolResult, error) {
		count.Add(1)
		capabilities := r.Session.InitializeParams().Capabilities
		if capabilities.Elicitation != nil || capabilities.Sampling != nil {
			t.Error("client advertised unsupported interactive capability")
		}
		return &protocol.CallToolResult{InputRequests: protocol.InputRequestMap{"human": &protocol.ElicitParams{Message: "Need a person", RequestedSchema: map[string]any{"type": "object", "properties": map[string]any{"answer": map[string]any{"type": "string"}}}}}}, nil
	})
	server := localServer(t, s, "")
	client := connectLocal(t, map[string]zenmcp.ServerConfig{"alpha": {URL: server.URL}})
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	registry, err := tool.NewRegistry(client.Tools())
	if err != nil {
		t.Fatal(err)
	}
	_, err = registry.Invoke(tool.Context{Context: ctx}, model.NewToolCall(model.ToolCallInput{Name: adapterName(t, client, "mcp__alpha__ask"), Arguments: json.RawMessage(`{}`)}))
	if err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("interactive request did not fail promptly: %v", err)
	}
	if count.Load() != 1 {
		t.Fatalf("interactive request replayed: count=%d", count.Load())
	}
}
