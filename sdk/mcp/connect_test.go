package mcp_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	protocol "github.com/modelcontextprotocol/go-sdk/mcp"
	zenmcp "github.com/tfukaza/zenloop/sdk/mcp"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
)

func localServer(t *testing.T, s *protocol.Server, header string) *httptest.Server {
	t.Helper()
	handler := protocol.NewStreamableHTTPHandler(func(*http.Request) *protocol.Server { return s }, &protocol.StreamableHTTPOptions{JSONResponse: true})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if header != "" && r.Header.Get("X-Test-Token") != header {
			http.Error(w, "missing test token", http.StatusUnauthorized)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	return server
}

func connectLocal(t *testing.T, configs map[string]zenmcp.ServerConfig) *zenmcp.Client {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	c, err := zenmcp.Connect(ctx, configs)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := c.Close(); err != nil {
			t.Error(err)
		}
	})
	return c
}

func adapterName(t *testing.T, c *zenmcp.Client, name string) string {
	t.Helper()
	for _, candidate := range c.Tools() {
		definition := candidate.Definition()
		if definition.Name == name {
			return name
		}
		metadata, ok := tool.Implementation(candidate).(interface {
			Source() string
			RemoteDefinition() json.RawMessage
		})
		if !ok {
			continue
		}
		var remote struct{ Name string }
		if err := json.Unmarshal(metadata.RemoteDefinition(), &remote); err != nil {
			t.Fatal(err)
		}
		if "mcp__"+metadata.Source()+"__"+remote.Name == name {
			return definition.Name
		}
	}
	t.Fatalf("adapter identity %q unavailable", name)
	return ""
}

func adapter(t *testing.T, c *zenmcp.Client, name string) tool.Tool {
	t.Helper()
	for _, candidate := range c.Tools() {
		if candidate.Definition().Name == adapterName(t, c, name) {
			return candidate
		}
	}
	t.Fatalf("adapter %q not found", name)
	return nil
}

func invokeAdapter(t *testing.T, c *zenmcp.Client, name, args string) (json.RawMessage, error) {
	t.Helper()
	r, err := tool.NewRegistry(c.Tools())
	if err != nil {
		t.Fatal(err)
	}
	result, err := r.Invoke(tool.Context{Context: t.Context()}, model.NewToolCall(model.ToolCallInput{ID: "local-call", Name: adapterName(t, c, name), Arguments: json.RawMessage(args)}))
	return result.Data, err
}

func objectSchema() map[string]any {
	return map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{"value": map[string]any{"type": "string"}}, "required": []any{"value"}}
}

func TestHTTPConnectAcquiresAllPagesAndValidatesBeforeRemoteInvocation(t *testing.T) {
	s := protocol.NewServer(&protocol.Implementation{Name: "fixture", Version: "1"}, &protocol.ServerOptions{PageSize: 1})
	var invoked atomic.Int32
	for _, name := range []string{"first", "middle", "last"} {
		name := name
		s.AddTool(&protocol.Tool{Name: name, Description: "Echo " + name, InputSchema: objectSchema(), OutputSchema: objectSchema()}, func(_ context.Context, r *protocol.CallToolRequest) (*protocol.CallToolResult, error) {
			invoked.Add(1)
			var args map[string]any
			if err := json.Unmarshal(r.Params.Arguments, &args); err != nil {
				return nil, err
			}
			return &protocol.CallToolResult{Content: []protocol.Content{&protocol.TextContent{Text: name}}, StructuredContent: args}, nil
		})
	}
	server := localServer(t, s, "secret")
	headers := map[string]string{"X-Test-Token": "secret"}
	client := connectLocal(t, map[string]zenmcp.ServerConfig{"alpha": {URL: server.URL, Headers: headers}})
	headers["X-Test-Token"] = "MUTATED"
	names := map[string]bool{}
	for _, candidate := range client.Tools() {
		names[candidate.Definition().Name] = true
	}
	for _, name := range []string{"first", "middle", "last"} {
		if !names[adapterName(t, client, "mcp__alpha__"+name)] {
			t.Fatalf("remote page omitted: %v", names)
		}
	}
	if len(names) != 3 {
		t.Fatalf("tool-only server published extra entries: %v", names)
	}
	if _, err := invokeAdapter(t, client, "mcp__alpha__first", `{"value":9}`); err == nil {
		t.Fatal("invalid remote input accepted")
	}
	if invoked.Load() != 0 {
		t.Fatal("invalid input reached remote server")
	}
	raw, err := invokeAdapter(t, client, "mcp__alpha__last", `{"value":"original"}`)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		StructuredContent map[string]any `json:"structuredContent"`
		Content           []struct{ Type, Text string }
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.StructuredContent["value"] != "original" || len(got.Content) != 1 || got.Content[0].Text != "last" || invoked.Load() != 1 {
		t.Fatalf("remote result changed: %s calls=%d", raw, invoked.Load())
	}
}

func TestCanonicalNamesAreStableAndCollisionSafe(t *testing.T) {
	s := protocol.NewServer(&protocol.Implementation{Name: "fixture", Version: "1"}, nil)
	s.AddTool(&protocol.Tool{Name: "echo", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *protocol.CallToolRequest) (*protocol.CallToolResult, error) {
		return &protocol.CallToolResult{Content: []protocol.Content{&protocol.TextContent{Text: "ok"}}}, nil
	})
	server := localServer(t, s, "")
	config := map[string]zenmcp.ServerConfig{"a-b": {URL: server.URL}, "a_b": {URL: server.URL}, strings.Repeat("long", 30): {URL: server.URL}}
	c := connectLocal(t, config)
	names := func(c *zenmcp.Client) []string {
		var out []string
		for _, candidate := range c.Tools() {
			name := candidate.Definition().Name
			if strings.HasPrefix(name, "mcp__") {
				out = append(out, name)
				if len(name) > 64 {
					t.Errorf("tool name exceeds model limit: %q", name)
				}
			}
		}
		return out
	}
	first := names(c)
	if len(first) != 3 || first[0] == first[1] || first[0] == first[2] || first[1] == first[2] {
		t.Fatalf("name collision: %v", first)
	}
	second := connectLocal(t, config)
	if !reflect.DeepEqual(first, names(second)) {
		t.Fatalf("canonical names changed across connections: %v vs %v", first, names(second))
	}
}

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

func TestHTTPAuthenticationRefreshesPerRequest(t *testing.T) {
	var token atomic.Int32
	token.Store(1)
	s := protocol.NewServer(&protocol.Implementation{Name: "fixture", Version: "1"}, nil)
	s.AddTool(&protocol.Tool{Name: "echo", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *protocol.CallToolRequest) (*protocol.CallToolResult, error) {
		return &protocol.CallToolResult{Content: []protocol.Content{&protocol.TextContent{Text: "authenticated"}}}, nil
	})
	handler := protocol.NewStreamableHTTPHandler(func(*http.Request) *protocol.Server { return s }, &protocol.StreamableHTTPOptions{JSONResponse: true})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.Error(w, "unexpected path", http.StatusBadRequest)
			return
		}
		if got := r.Header.Get("Authorization"); got != "Bearer "+strconv.Itoa(int(token.Load())) {
			http.Error(w, "unexpected credential", http.StatusUnauthorized)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	client := connectLocal(t, map[string]zenmcp.ServerConfig{"alpha": {
		URL: server.URL, Headers: map[string]string{"X-Static": "unchanged"},
		Authenticate: func(ctx context.Context, r *http.Request) error {
			if ctx != r.Context() || r.Header.Get("X-Static") != "unchanged" {
				return errors.New("authentication did not receive configured request")
			}
			r.Header.Set("Authorization", "Bearer "+strconv.Itoa(int(token.Load())))
			r.URL.Path = "/changed-by-callback"
			return nil
		},
	}})
	token.Store(2)
	registry, err := tool.NewRegistry(client.Tools())
	if err != nil {
		t.Fatal(err)
	}
	_, err = registry.Invoke(tool.Context{Context: t.Context()}, model.NewToolCall(model.ToolCallInput{Name: adapterName(t, client, "mcp__alpha__echo"), Arguments: json.RawMessage(`{}`)}))
	if err != nil {
		t.Fatal(err)
	}
}

func TestHTTPAuthenticationRejectsRedirects(t *testing.T) {
	var destinationRequests atomic.Int32
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		destinationRequests.Add(1)
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer destination.Close()
	for _, target := range []string{"/same-origin", destination.URL} {
		t.Run(target, func(t *testing.T) {
			var sameOriginRedirects atomic.Int32
			origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/same-origin" {
					sameOriginRedirects.Add(1)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				http.Redirect(w, r, target, http.StatusTemporaryRedirect)
			}))
			defer origin.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			client, err := zenmcp.Connect(ctx, map[string]zenmcp.ServerConfig{"redirect": {
				URL: origin.URL,
				Authenticate: func(_ context.Context, r *http.Request) error {
					r.Header.Set("Authorization", "Bearer test-token")
					return nil
				},
			}})
			if client != nil {
				_ = client.Close()
			}
			if err == nil || !strings.Contains(err.Error(), "cannot follow redirects") ||
				sameOriginRedirects.Load() != 0 || destinationRequests.Load() != 0 {
				t.Fatalf("redirect was not rejected before dispatch: %v", err)
			}
		})
	}
}

func TestHTTPAuthenticationErrorsPreventDispatch(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer server.Close()
	const sentinel = "sensitive authentication diagnostic"
	authErr := errors.New(sentinel)
	client, err := zenmcp.Connect(t.Context(), map[string]zenmcp.ServerConfig{"alpha": {
		URL: server.URL,
		Authenticate: func(context.Context, *http.Request) error {
			return authErr
		},
	}})
	if client != nil {
		_ = client.Close()
	}
	if !errors.Is(err, authErr) || strings.Contains(err.Error(), sentinel) || requests.Load() != 0 {
		t.Fatalf("authentication error was not safely reported: %v", err)
	}
}

func TestHTTPAuthenticationRequiresSecureTransport(t *testing.T) {
	authenticate := func(context.Context, *http.Request) error {
		t.Error("authenticate ran before validating the endpoint")
		return errors.New("unexpected authentication")
	}
	for _, cfg := range []zenmcp.ServerConfig{
		{URL: "http://localhost:8319", Authenticate: authenticate},
		{URL: "http://192.0.2.1", Authenticate: authenticate},
		{Command: filepath.Join(t.TempDir(), "missing-program"), Authenticate: authenticate},
	} {
		client, err := zenmcp.Connect(t.Context(), map[string]zenmcp.ServerConfig{"alpha": cfg})
		if client != nil {
			_ = client.Close()
		}
		if err == nil || !strings.Contains(err.Error(), "authentication") {
			t.Fatalf("insecure transport was accepted: %v", err)
		}
	}
}

func TestHTTPAuthenticationRejectsStaticAuthorization(t *testing.T) {
	for _, cfg := range []zenmcp.ServerConfig{
		{URL: "http://127.0.0.1:1", Headers: map[string]string{"authoriZation": "sentinel"}},
		{URL: "http://user:sentinel@127.0.0.1:1"},
	} {
		cfg.Authenticate = func(context.Context, *http.Request) error {
			t.Error("authenticate ran before validating headers")
			return nil
		}
		client, err := zenmcp.Connect(t.Context(), map[string]zenmcp.ServerConfig{"alpha": cfg})
		if client != nil {
			_ = client.Close()
		}
		if err == nil || !strings.Contains(err.Error(), "cannot combine") || strings.Contains(err.Error(), "sentinel") {
			t.Fatalf("static authorization was not safely rejected: %v", err)
		}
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

func legacyJSONPeer(t *testing.T, toolResult string, repeatedCursor bool) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	pages := new(atomic.Int32)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		var request struct {
			ID     json.RawMessage
			Method string
			Params json.RawMessage
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		if len(request.ID) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		var result json.RawMessage
		switch request.Method {
		case "initialize":
			result = json.RawMessage(`{"protocolVersion":"2025-11-25","capabilities":{"tools":{},"resources":{},"prompts":{}},"serverInfo":{"name":"legacy","version":"1"}}`)
		case "tools/list":
			if count := pages.Add(1); count > 4 {
				http.Error(w, "pagination fixture guard", 400)
				return
			}
			suffix := ""
			if repeatedCursor {
				suffix = `,"nextCursor":"repeated"`
			}
			result = json.RawMessage(`{"tools":[{"name":"echo","description":"Legacy echo","inputSchema":{"type":"object"},"outputSchema":{"type":"object","properties":{"count":{"type":"integer"}},"required":["count"]}}]` + suffix + `}`)
		case "tools/call", "prompts/get":
			result = json.RawMessage(toolResult)
		case "resources/read":
			result = json.RawMessage(`{"contents":[{"uri":"legacy://data","mimeType":"text/plain","text":"LEGACY_RESOURCE"}],"vendor_field":{"integer":9007199254740993}}`)
		default:
			http.Error(w, "unexpected method "+request.Method, 400)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      json.RawMessage `json:"id"`
			Result  json.RawMessage `json:"result"`
		}{"2.0", request.ID, result}); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(server.Close)
	return server, pages
}

func TestLegacy2025HTTPPreservesRawToolAndResourceResults(t *testing.T) {
	server, _ := legacyJSONPeer(t, `{"content":[{"type":"text","text":"LEGACY_TEXT"}],"structuredContent":{"count":9007199254740993},"vendor_field":"PRESERVED"}`, false)
	client := connectLocal(t, map[string]zenmcp.ServerConfig{"legacy": {URL: server.URL}})
	raw, err := invokeAdapter(t, client, "mcp__legacy__echo", `{}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"count":9007199254740993`) || !strings.Contains(string(raw), `"vendor_field":"PRESERVED"`) {
		t.Fatalf("legacy tool raw result changed: %s", raw)
	}
	raw, err = invokeAdapter(t, client, "read_mcp_resource", `{"server":"legacy","uri":"legacy://data"}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"integer":9007199254740993`) || !strings.Contains(string(raw), "LEGACY_RESOURCE") {
		t.Fatalf("legacy resource raw result changed: %s", raw)
	}
}

func TestRepeatedToolListCursorFailsWithoutUnboundedDiscovery(t *testing.T) {
	server, pages := legacyJSONPeer(t, `{"content":[]}`, true)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	client, err := zenmcp.Connect(ctx, map[string]zenmcp.ServerConfig{"legacy": {URL: server.URL}})
	if client != nil {
		_ = client.Close()
	}
	if err == nil || errors.Is(err, context.DeadlineExceeded) || !strings.Contains(strings.ToLower(err.Error()), "cursor") {
		t.Fatalf("repeated cursor was not rejected explicitly: %v", err)
	}
	if pages.Load() > 3 {
		t.Fatalf("repeated cursor caused unbounded acquisition: pages=%d", pages.Load())
	}
}

func TestDeclaredStructuredOutputSchemaIsValidatedAgainstRawResult(t *testing.T) {
	server, _ := legacyJSONPeer(t, `{"content":[{"type":"text","text":"Looks valid"}],"structuredContent":{"count":"INVALID_INTEGER"}}`, false)
	client := connectLocal(t, map[string]zenmcp.ServerConfig{"legacy": {URL: server.URL}})
	if _, err := invokeAdapter(t, client, "mcp__legacy__echo", `{}`); err == nil {
		t.Fatal("invalid structured output bypassed remote schema")
	}
}

func TestUnknownFutureContentIsRetainedAndNoticedForToolsAndPrompts(t *testing.T) {
	for _, prompt := range []bool{false, true} {
		t.Run(map[bool]string{false: "tool", true: "prompt"}[prompt], func(t *testing.T) {
			raw := `{"content":[{"type":"text","text":"BEFORE"},{"type":"future_mesh","data":"BINARY_PRIVATE_SENTINEL"},{"type":"text","text":"AFTER"}],"structuredContent":{"count":7}}`
			if prompt {
				raw = `{"description":"Future prompt","messages":[{"role":"user","content":{"type":"text","text":"BEFORE"}},{"role":"user","content":{"type":"future_mesh","data":"BINARY_PRIVATE_SENTINEL"}},{"role":"assistant","content":{"type":"text","text":"AFTER"}}]}`
			}
			server, _ := legacyJSONPeer(t, raw, false)
			client := connectLocal(t, map[string]zenmcp.ServerConfig{"legacy": {URL: server.URL}})
			registry, err := tool.NewRegistry(client.Tools())
			if err != nil {
				t.Fatal(err)
			}
			name, args := adapterName(t, client, "mcp__legacy__echo"), `{}`
			if prompt {
				name, args = "get_mcp_prompt", `{"server":"legacy","name":"future"}`
			}
			result, err := registry.Invoke(tool.Context{Context: t.Context()}, model.NewToolCall(model.ToolCallInput{Name: name, Arguments: json.RawMessage(args)}))
			if err != nil {
				t.Fatalf("upstream typed decoder discarded future raw result: %v", err)
			}
			if !strings.Contains(string(result.Data), "future_mesh") || !strings.Contains(string(result.Data), "BINARY_PRIVATE_SENTINEL") {
				t.Fatalf("future protocol content discarded: %s", result.Data)
			}
			if len(result.Content) != 3 || result.Content[0].Text != "BEFORE" || result.Content[2].Text != "AFTER" || !strings.Contains(result.Content[1].Text, "unavailable") {
				t.Fatalf("future content omitted without ordered notice: %+v", result.Content)
			}
			for _, part := range result.Content {
				if strings.Contains(part.Text, "BINARY_PRIVATE_SENTINEL") {
					t.Fatal("unsupported binary content leaked into model projection")
				}
			}
		})
	}
}
