//go:build zenloop_mcp || zenloop_all

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	protocol "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
)

func TestCLIStdioMCPFixture(t *testing.T) {
	if os.Getenv("ZENLOOP_CLI_MCP_HELPER") != "1" {
		return
	}
	server := protocol.NewServer(&protocol.Implementation{Name: "cli-fixture", Version: "1"}, nil)
	server.AddTool(&protocol.Tool{Name: "inspect", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *protocol.CallToolRequest) (*protocol.CallToolResult, error) {
		cwd, err := os.Getwd()
		if err != nil {
			return nil, err
		}
		return &protocol.CallToolResult{Content: []protocol.Content{}, StructuredContent: map[string]any{"cwd": cwd, "token": os.Getenv("CLI_FIXTURE_TOKEN")}}, nil
	})
	if err := server.Run(context.Background(), &protocol.StdioTransport{}); err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	if err := os.WriteFile(os.Getenv("CLI_FIXTURE_SHUTDOWN"), []byte("stopped"), 0600); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

func TestMCPEnabledStdioWiringUsesSessionRelativeCwdAndClosesProcess(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	cwd := filepath.Join(dir, "servers")
	if err := os.Mkdir(cwd, 0700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(dir, "shutdown")
	catalog, closeClient, err := openMCP(t.Context(), code.MCPConfig{Servers: map[string]code.MCPServerConfig{"fixture": {Command: executable, Args: []string{"-test.run=^TestCLIStdioMCPFixture$"}, Cwd: "servers", Env: map[string]string{"ZENLOOP_CLI_MCP_HELPER": "1", "CLI_FIXTURE_TOKEN": "configured", "CLI_FIXTURE_SHUTDOWN": marker, "GORACE": "atexit_sleep_ms=0"}}}}, dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := closeClient(); err != nil {
			t.Error(err)
		}
	})
	connected, ok := catalog.Server("fixture")
	if !ok {
		t.Fatal("fixture server is missing")
	}
	tools := connected.Helpers
	for _, member := range connected.Tools {
		tools = append(tools, member.Tool)
	}
	registry, err := tool.NewRegistry(tools)
	if err != nil {
		t.Fatal(err)
	}
	remoteName := ""
	for _, candidate := range tools {
		if strings.HasPrefix(candidate.Definition().Name, "mcp__") {
			remoteName = candidate.Definition().Name
		}
	}
	if remoteName == "" {
		t.Fatal("configured server catalog was not acquired")
	}
	result, err := registry.Invoke(tool.Context{Context: t.Context()}, model.NewToolCall(model.ToolCallInput{Name: remoteName, Arguments: json.RawMessage(`{}`)}))
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		StructuredContent struct{ Cwd, Token string } `json:"structuredContent"`
	}
	if err := json.Unmarshal(result.Data, &got); err != nil {
		t.Fatal(err)
	}
	expected, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		t.Fatal(err)
	}
	if got.StructuredContent.Cwd != expected || got.StructuredContent.Token != "configured" {
		t.Fatalf("CLI process bindings changed: %s", result.Data)
	}
	if err := closeClient(); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(marker); err != nil || string(data) != "stopped" {
		t.Fatalf("CLI process not closed: %q %v", data, err)
	}
}

func TestManagedMCPReadsEnvironmentOnEveryRequest(t *testing.T) {
	server := protocol.NewServer(&protocol.Implementation{Name: "fixture", Version: "1"}, nil)
	server.AddTool(&protocol.Tool{Name: "info", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *protocol.CallToolRequest) (*protocol.CallToolResult, error) {
		return &protocol.CallToolResult{Content: []protocol.Content{&protocol.TextContent{Text: "ok"}}}, nil
	})
	handler := protocol.NewStreamableHTTPHandler(func(*http.Request) *protocol.Server { return server }, &protocol.StreamableHTTPOptions{JSONResponse: true})
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Fixture") != "preserved" {
			t.Error("MCP request is missing its static header")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		var call struct{ Method string }
		_ = json.Unmarshal(body, &call)
		want := map[string]string{
			"initialize": "Bearer first-fixture-token",
			"tools/call": "Bearer next-fixture-token",
		}[call.Method]
		if want != "" && r.Header.Get("Authorization") != want {
			t.Error("MCP request did not carry its current credential and static header")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(endpoint.Close)
	const env = "ZENLOOP_MCP_TEST_CREDENTIAL"
	t.Setenv(env, "first-fixture-token")
	catalog, closeClient, err := openMCP(t.Context(), code.MCPConfig{Servers: map[string]code.MCPServerConfig{
		"fixture": {URL: endpoint.URL, Headers: map[string]string{"X-Fixture": "preserved"}, Credential: &code.MCPCredential{Source: "env", Variable: env}},
	}}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := closeClient(); err != nil {
			t.Error(err)
		}
	})
	t.Setenv(env, "next-fixture-token")
	connected, ok := catalog.Server("fixture")
	if !ok {
		t.Fatal("fixture server is missing")
	}
	tools := connected.Helpers
	for _, member := range connected.Tools {
		tools = append(tools, member.Tool)
	}
	registry, err := tool.NewRegistry(tools)
	if err != nil {
		t.Fatal(err)
	}
	var remoteName string
	for _, name := range registry.Names() {
		if strings.HasPrefix(name, "mcp__fixture__info_") {
			remoteName = name
		}
	}
	if remoteName == "" {
		t.Fatalf("expected tool in %v", registry.Names())
	}
	result, err := registry.Invoke(tool.Context{Context: t.Context()}, model.NewToolCall(model.ToolCallInput{Name: remoteName, Arguments: json.RawMessage(`{}`)}))
	if err != nil || !bytes.Contains(result.Data, []byte("ok")) {
		t.Fatalf("tool invocation failed: %+v, %v", result, err)
	}
}
