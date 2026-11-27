---
layout: ../../../../layouts/Docs.astro
title: "sdk/mcp API"
---

# sdk/mcp API


Import `github.com/tfukaza/zenloop/sdk/mcp`. This reference includes all exported declarations and their source comments.

[Source](https://github.com/tfukaza/zenloop/tree/main/sdk/mcp)

```go
package mcp // import "github.com/tfukaza/zenloop/sdk/mcp"

Package mcp adapts optional Model Context Protocol servers to Zenloop tools.
Clients own connections; close them after dependent sessions finish.

TYPES

type Client struct {
	// Has unexported fields.
}
    Client owns a fixed catalog and shared concurrent connections.

func Connect(ctx context.Context, servers map[string]ServerConfig) (_ *Client, err error)
    Connect snapshots configuration and acquires complete tool catalogs before
    returning. Failure closes partially initialized connections. ctx bounds
    initialization, not client lifetime.

func (c *Client) Close() error
    Close releases all connections exactly once. Calls must finish before Close.

func (c *Client) Descriptions() map[string]string
    Descriptions returns owned server summaries without schemas or credentials.

func (c *Client) GetPrompt(ctx context.Context, server, name string, args map[string]string) (tool.Result, error)
    GetPrompt retrieves prompt messages as data, without changing agent
    instructions.

func (c *Client) ListPrompts(ctx context.Context, server, cursor string) (tool.Result, error)
    ListPrompts lists one page of prompt metadata.

func (c *Client) ListResourceTemplates(ctx context.Context, server, cursor string) (tool.Result, error)
    ListResourceTemplates lists one page of URI templates.

func (c *Client) ListResources(ctx context.Context, server, cursor string) (tool.Result, error)
    ListResources lists one server page. An empty cursor starts enumeration.

func (c *Client) ReadResource(ctx context.Context, server, uri string) (tool.Result, error)
    ReadResource reads a URI from the named server without mounting it into a
    namespace.

func (c *Client) Tools() []tool.Tool
    Tools returns registered immutable adapters in deterministic order.

type ServerConfig struct {
	Command     string
	Args        []string
	Env         map[string]string
	Cwd         string
	URL         string
	Headers     map[string]string
	Description string
	HTTPClient  *http.Client
}
    ServerConfig configures one server. Exactly one of Command and URL is
    required. Env overrides inherited environment. HTTPClient and its transport
    remain host-owned.
```
