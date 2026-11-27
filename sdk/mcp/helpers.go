package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	protocol "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tfukaza/zenloop/sdk/tool"
)

var helperNames = []string{"list_mcp_resources", "list_mcp_resource_templates", "read_mcp_resource", "list_mcp_prompts", "get_mcp_prompt"}

type helper struct {
	client *Client
	name   string
}

func (t helper) Definition() tool.Definition {
	p := map[string]any{"server": map[string]any{"type": "string"}}
	required := []string{"server"}
	switch t.name {
	case "read_mcp_resource":
		p["uri"] = map[string]any{"type": "string"}
		required = append(required, "uri")
	case "get_mcp_prompt":
		p["name"] = map[string]any{"type": "string"}
		p["arguments"] = map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}}
		required = append(required, "name")
	default:
		p["cursor"] = map[string]any{"type": "string"}
	}
	return tool.Definition{Name: t.name, Description: "Access MCP server resources or prompt messages as data. Specify a configured server.", Parameters: map[string]any{"type": "object", "properties": p, "required": required, "additionalProperties": false}, OutputSchema: map[string]any{"type": "object"}}
}
func (t helper) Execute(c tool.Context, raw json.RawMessage) (tool.Result, error) {
	var in struct {
		Server    string            `json:"server"`
		URI       string            `json:"uri"`
		Name      string            `json:"name"`
		Arguments map[string]string `json:"arguments"`
		Cursor    string            `json:"cursor"`
	}
	if e := tool.DecodeArguments(raw, &in); e != nil {
		return tool.Result{}, e
	}
	s, ok := t.client.sessions[in.Server]
	if !ok {
		return tool.Result{}, fmt.Errorf("unknown MCP server %q", in.Server)
	}
	capture := &rawCapture{}
	transport := t.client.captures[in.Server]
	defer transport.release(capture)
	c.Context = context.WithValue(c.Context, captureKey{}, capture)
	var e error
	switch t.name {
	case "list_mcp_resources":
		_, e = s.ListResources(c.Context, &protocol.ListResourcesParams{Cursor: in.Cursor})
	case "list_mcp_resource_templates":
		_, e = s.ListResourceTemplates(c.Context, &protocol.ListResourceTemplatesParams{Cursor: in.Cursor})
	case "read_mcp_resource":
		_, e = s.ReadResource(c.Context, &protocol.ReadResourceParams{URI: in.URI})
	case "list_mcp_prompts":
		_, e = s.ListPrompts(c.Context, &protocol.ListPromptsParams{Cursor: in.Cursor})
	case "get_mcp_prompt":
		_, e = s.GetPrompt(c.Context, &protocol.GetPromptParams{Name: in.Name, Arguments: in.Arguments})
	}
	b := transport.release(capture)
	if len(b) == 0 {
		if e != nil {
			return tool.Result{}, e
		}
		return tool.Result{}, fmt.Errorf("MCP response capture unavailable")
	}
	if err := c.Err(); err != nil {
		return tool.Result{}, err
	}
	var state struct {
		ResultType string `json:"resultType"`
	}
	if err := json.Unmarshal(b, &state); err != nil {
		return tool.Result{}, err
	}
	if state.ResultType == "input_required" {
		return tool.Result{}, fmt.Errorf("MCP server requires unsupported human input")
	}

	if len(b) > 8<<20 {
		return tool.Result{}, fmt.Errorf("MCP result exceeds 8 MiB")
	}
	return textualResult(b), nil
}
