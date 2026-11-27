package mcp_test

import (
	"context"
	"encoding/json"
	"errors"
	zenmcp "github.com/tfukaza/zenloop/sdk/mcp"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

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
