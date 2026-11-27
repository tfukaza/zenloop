package mcp_test

import (
	"context"
	"encoding/json"
	protocol "github.com/modelcontextprotocol/go-sdk/mcp"
	zenmcp "github.com/tfukaza/zenloop/sdk/mcp"
	"strings"
	"testing"
)

func TestResourceAndPromptHelpersKeepServerIdentityAndArguments(t *testing.T) {
	s := protocol.NewServer(&protocol.Implementation{Name: "fixture", Version: "1"}, &protocol.ServerOptions{PageSize: 1})
	for _, uri := range []string{"fixture://a", "fixture://b"} {
		uri := uri
		s.AddResource(&protocol.Resource{URI: uri, Name: uri, MIMEType: "text/plain"}, func(_ context.Context, r *protocol.ReadResourceRequest) (*protocol.ReadResourceResult, error) {
			return &protocol.ReadResourceResult{Contents: []*protocol.ResourceContents{{URI: r.Params.URI, MIMEType: "text/plain", Text: "READ " + r.Params.URI}}}, nil
		})
	}
	s.AddResourceTemplate(&protocol.ResourceTemplate{URITemplate: "fixture://items/{name}", Name: "item"}, func(_ context.Context, r *protocol.ReadResourceRequest) (*protocol.ReadResourceResult, error) {
		return &protocol.ReadResourceResult{Contents: []*protocol.ResourceContents{{URI: r.Params.URI, Text: "TEMPLATE " + r.Params.URI}}}, nil
	})
	s.AddPrompt(&protocol.Prompt{Name: "plan", Description: "Prepare a plan", Arguments: []*protocol.PromptArgument{{Name: "person", Required: true}}}, func(_ context.Context, r *protocol.GetPromptRequest) (*protocol.GetPromptResult, error) {
		return &protocol.GetPromptResult{Description: "PLAN", Messages: []*protocol.PromptMessage{{Role: "user", Content: &protocol.TextContent{Text: "USER " + r.Params.Arguments["person"]}}, {Role: "assistant", Content: &protocol.TextContent{Text: "ASSISTANT DATA"}}}}, nil
	})
	server := localServer(t, s, "")
	client := connectLocal(t, map[string]zenmcp.ServerConfig{"alpha": {URL: server.URL}})
	first, err := invokeAdapter(t, client, "list_mcp_resources", `{"server":"alpha"}`)
	if err != nil {
		t.Fatal(err)
	}
	var page struct {
		Resources  []struct{ URI string }
		NextCursor string `json:"nextCursor"`
	}
	if err := json.Unmarshal(first, &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Resources) != 1 || page.NextCursor == "" {
		t.Fatalf("resource page: %s", first)
	}
	args, _ := json.Marshal(map[string]string{"server": "alpha", "cursor": page.NextCursor})
	second, err := invokeAdapter(t, client, "list_mcp_resources", string(args))
	if err != nil {
		t.Fatal(err)
	}
	var last struct {
		Resources  []struct{ URI string }
		NextCursor string `json:"nextCursor"`
	}
	if err := json.Unmarshal(second, &last); err != nil {
		t.Fatal(err)
	}
	if len(last.Resources) != 1 || last.Resources[0].URI == page.Resources[0].URI || last.NextCursor != "" {
		t.Fatalf("resource continuation duplicated or omitted content: %s then %s", first, second)
	}
	for _, tc := range []struct{ name, args, marker string }{
		{"list_mcp_resource_templates", `{"server":"alpha"}`, "fixture://items/{name}"},
		{"read_mcp_resource", `{"server":"alpha","uri":"fixture://b"}`, "READ fixture://b"},
		{"read_mcp_resource", `{"server":"alpha","uri":"fixture://items/widget"}`, "TEMPLATE fixture://items/widget"},
		{"list_mcp_prompts", `{"server":"alpha"}`, "Prepare a plan"},
		{"get_mcp_prompt", `{"server":"alpha","name":"plan","arguments":{"person":"Rory"}}`, "USER Rory"},
	} {
		t.Run(tc.name+tc.marker, func(t *testing.T) {
			raw, err := invokeAdapter(t, client, tc.name, tc.args)
			if err != nil || !strings.Contains(string(raw), tc.marker) {
				t.Fatalf("helper identity/arguments: %s %v", raw, err)
			}
		})
	}
	if _, err := invokeAdapter(t, client, "read_mcp_resource", `{"server":"unknown","uri":"fixture://a"}`); err == nil {
		t.Fatal("unknown server silently selected another connection")
	}
}
