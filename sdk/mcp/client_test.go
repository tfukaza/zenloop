package mcp_test

import (
	"context"
	"encoding/json"
	protocol "github.com/modelcontextprotocol/go-sdk/mcp"
	zenmcp "github.com/tfukaza/zenloop/sdk/mcp"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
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
	for _, name := range []string{"list_mcp_resources", "list_mcp_resource_templates", "read_mcp_resource", "list_mcp_prompts", "get_mcp_prompt"} {
		if !names[name] {
			t.Fatalf("helper omitted: %v", names)
		}
	}
	if len(names) != 8 {
		t.Fatalf("catalog entries=%d want=8", len(names))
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
	original := adapter(t, client, "mcp__alpha__first").Definition()
	original.Parameters["properties"].(map[string]any)["value"].(map[string]any)["type"] = "number"
	if _, err := invokeAdapter(t, client, "mcp__alpha__first", `{"value":"snapshot"}`); err != nil {
		t.Fatalf("returned schema mutated retained registration: %v", err)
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
