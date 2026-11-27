package mcp_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	protocol "github.com/modelcontextprotocol/go-sdk/mcp"
	zenmcp "github.com/tfukaza/zenloop/sdk/mcp"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"strings"
	"testing"
)

func TestRemoteContentPreservesProtocolDataAndProjectsOrderedText(t *testing.T) {
	s := protocol.NewServer(&protocol.Implementation{Name: "fixture", Version: "1"}, nil)
	image := []byte("BINARY_PAYLOAD_SENTINEL")
	s.AddTool(&protocol.Tool{Name: "media", Description: "media", InputSchema: map[string]any{"type": "object"}, Meta: protocol.Meta{"vendor/alwaysLoad": true}}, func(context.Context, *protocol.CallToolRequest) (*protocol.CallToolResult, error) {
		return &protocol.CallToolResult{Content: []protocol.Content{&protocol.TextContent{Text: "BEFORE"}, &protocol.ImageContent{MIMEType: "image/png", Data: image}, &protocol.TextContent{Text: "AFTER"}}, StructuredContent: map[string]any{"value": "STRUCTURED"}}, nil
	})
	s.AddTool(&protocol.Tool{Name: "array", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *protocol.CallToolRequest) (*protocol.CallToolResult, error) {
		return &protocol.CallToolResult{Content: []protocol.Content{}, StructuredContent: []any{"first", 42}}, nil
	})
	s.AddTool(&protocol.Tool{Name: "failure", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *protocol.CallToolRequest) (*protocol.CallToolResult, error) {
		return &protocol.CallToolResult{IsError: true, Content: []protocol.Content{&protocol.TextContent{Text: "REMOTE_FAILURE_DETAIL"}}, StructuredContent: map[string]any{"reason": "kept"}}, nil
	})
	server := localServer(t, s, "")
	client := connectLocal(t, map[string]zenmcp.ServerConfig{"alpha": {URL: server.URL}})
	registry, err := tool.NewRegistry(client.Tools())
	if err != nil {
		t.Fatal(err)
	}
	invoke := func(remote string) (tool.Result, error) {
		return registry.Invoke(tool.Context{Context: t.Context()}, model.NewToolCall(model.ToolCallInput{Name: adapterName(t, client, "mcp__alpha__"+remote), Arguments: json.RawMessage(`{}`)}))
	}
	result, err := invoke("media")
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Content           []struct{ Type, Text, Data, MimeType string }
		StructuredContent map[string]any `json:"structuredContent"`
	}
	if err := json.Unmarshal(result.Data, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Content) != 3 || got.Content[1].Type != "image" || got.Content[1].Data != base64.StdEncoding.EncodeToString(image) || got.StructuredContent["value"] != "STRUCTURED" {
		t.Fatalf("protocol content lost: %s", result.Data)
	}
	if len(result.Content) != 3 || result.Content[0].Text != "BEFORE" || !strings.Contains(result.Content[1].Text, "invalid or unsupported image") || result.Content[2].Text != "AFTER" {
		t.Fatalf("model content ordering: %+v", result.Content)
	}
	for _, part := range result.Content {
		if strings.Contains(part.Text, base64.StdEncoding.EncodeToString(image)) || strings.Contains(part.Text, "BINARY_PAYLOAD_SENTINEL") {
			t.Fatal("binary payload leaked into textual projection")
		}
	}
	meta := tool.Implementation(adapter(t, client, "mcp__alpha__media")).(interface{ RemoteDefinition() json.RawMessage }).RemoteDefinition()
	if !strings.Contains(string(meta), "vendor/alwaysLoad") {
		t.Fatalf("vendor metadata discarded: %s", meta)
	}
	array, err := invoke("array")
	if err != nil {
		t.Fatal(err)
	}
	var arrayData struct {
		StructuredContent []any `json:"structuredContent"`
	}
	if err := json.Unmarshal(array.Data, &arrayData); err != nil || len(arrayData.StructuredContent) != 2 || arrayData.StructuredContent[0] != "first" {
		t.Fatalf("array structured data lost: %s %v", array.Data, err)
	}
	failure, err := invoke("failure")
	if err == nil || !strings.Contains(string(failure.Data), `"isError":true`) || !strings.Contains(string(failure.Data), "REMOTE_FAILURE_DETAIL") || !strings.Contains(string(failure.Data), "kept") {
		t.Fatalf("remote error lost data: %+v %v", failure, err)
	}
}
