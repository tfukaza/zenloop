package mcp

import (
	"context"
	"encoding/json"
	"github.com/tfukaza/zenloop/sdk/tool"
)

func (c *Client) request(ctx context.Context, name string, args any) (tool.Result, error) {
	raw, err := json.Marshal(args)
	if err != nil {
		return tool.Result{}, err
	}
	return (helper{client: c, name: name}).Execute(tool.Context{Context: ctx}, raw)
}

// ListResources lists one server page. An empty cursor starts enumeration.
func (c *Client) ListResources(ctx context.Context, server, cursor string) (tool.Result, error) {
	return c.request(ctx, "list_mcp_resources", map[string]string{"server": server, "cursor": cursor})
}

// ListResourceTemplates lists one page of URI templates.
func (c *Client) ListResourceTemplates(ctx context.Context, server, cursor string) (tool.Result, error) {
	return c.request(ctx, "list_mcp_resource_templates", map[string]string{"server": server, "cursor": cursor})
}

// ReadResource reads a URI from the named server without mounting it into a namespace.
func (c *Client) ReadResource(ctx context.Context, server, uri string) (tool.Result, error) {
	return c.request(ctx, "read_mcp_resource", map[string]string{"server": server, "uri": uri})
}

// ListPrompts lists one page of prompt metadata.
func (c *Client) ListPrompts(ctx context.Context, server, cursor string) (tool.Result, error) {
	return c.request(ctx, "list_mcp_prompts", map[string]string{"server": server, "cursor": cursor})
}

// GetPrompt retrieves prompt messages as data, without changing agent instructions.
func (c *Client) GetPrompt(ctx context.Context, server, name string, args map[string]string) (tool.Result, error) {
	return c.request(ctx, "get_mcp_prompt", map[string]any{"server": server, "name": name, "arguments": args})
}
