package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	protocol "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tfukaza/zenloop/sdk/tool"
)

var helperNames = []string{"list_mcp_resources", "list_mcp_resource_templates", "read_mcp_resource", "list_mcp_prompts", "get_mcp_prompt"}

type helper struct {
	client *Client
	name   string
}

func (c *Client) supportsHelper(server, name string) bool {
	s := c.sessions[server]
	if s == nil {
		return false
	}
	caps := s.InitializeResult().Capabilities
	switch name {
	case "list_mcp_prompts", "get_mcp_prompt":
		return caps.Prompts != nil
	case "list_mcp_resources", "list_mcp_resource_templates", "read_mcp_resource":
		return caps.Resources != nil
	}
	return false
}

func (t helper) RuntimeContextMCPServers() []string {
	names := slices.Sorted(maps.Keys(t.client.sessions))
	return slices.DeleteFunc(names, func(name string) bool { return !t.client.supportsHelper(name, t.name) })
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
	if !t.client.supportsHelper(in.Server, t.name) {
		return tool.Result{}, fmt.Errorf("MCP server %q does not support %s", in.Server, t.name)
	}
	s := t.client.sessions[in.Server]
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
	if state.ResultType == resultTypeInputRequired {
		return tool.Result{}, fmt.Errorf("MCP server requires unsupported human input")
	}

	if len(b) > maxResponseBytes {
		return tool.Result{}, fmt.Errorf("MCP result exceeds %d MiB", maxResponseBytes>>20)
	}
	return textualResult(b), nil
}
