---
slug: sdk/architecture/mcp-tools
---

# MCP tools

An MCP server makes tools available to an agent. ZenLoop can launch a local server over stdio or connect to a remote server over Streamable HTTP, including on a private network the ZenLoop host can reach. A supported model provider can also connect to a remote server directly.

## Credentials and connection ownership

With `connection: zenloop`, ZenLoop lists and calls the tools. It sends any MCP credential directly to the MCP endpoint. Provider-hosted search can still use the tool definitions ZenLoop supplies, with the MCP credential kept on the ZenLoop side of the connection.

With `connection: provider`, the model provider lists and calls the tools from its own infrastructure. The provider must be able to reach the server at a public HTTPS endpoint. If the server requires authentication, ZenLoop resolves an MCP bearer token for each model generation and sends it in the provider's MCP configuration. The MCP token authorizes access to the MCP server. The model API credential separately authorizes access to the model provider.

In Code, set the server's `credential` source to `env` or `keychain`. A Go host can supply a `model.ProviderMCP.Token` resolver. For OAuth, your application obtains and refreshes the access token. Omit the credential for an unauthenticated endpoint. Provider connections accept a bearer token through these settings. Custom HTTP headers are available on ZenLoop-managed connections. [MCP configuration reference](../../../code/03-reference/03-tools/02-mcp-configuration.md#remote-credentials)

## MCP support by provider

### OpenAI Responses

ZenLoop sends the URL as `server_url` and the optional access token as `authorization` on an `mcp` tool. OpenAI uses the token to list and call tools over Streamable HTTP or legacy HTTP/SSE. OpenAI documents `authorization` as request-only and requires a fresh submission of the value on each request. For private servers, OpenAI separately offers Secure MCP Tunnel via `tunnel_id`. ZenLoop's Responses integration exposes the URL-based connection. [OpenAI MCP authentication](https://developers.openai.com/api/docs/guides/tools-connectors-mcp#authentication) · [Secure MCP Tunnel](https://developers.openai.com/api/docs/guides/secure-mcp-tunnels)

Hosted search can defer the provider-connected server's catalog. When ZenLoop owns the connection, it can group the server's deferred functions into a namespace. The model sees the namespace name and description up front and loads individual definitions through search. [OpenAI tool search](https://developers.openai.com/api/docs/guides/tools-tool-search#use-namespaces-where-possible)

### Anthropic Messages

ZenLoop uses the direct Messages API's MCP connector beta. It sends the URL and optional `authorization_token` in the matching `mcp_servers` entry. Anthropic uses the token to list and call tools over Streamable HTTP or legacy HTTP/SSE. An `mcp_toolset` controls which tools are enabled and can defer loading the catalog. When ZenLoop owns the connection and uses hosted search, it submits individual deferred function definitions. [Anthropic MCP connector](https://platform.claude.com/docs/en/agents-and-tools/mcp-connector) · [Anthropic tool search](https://platform.claude.com/docs/en/agents-and-tools/tool-use/tool-search-tool)

### Gemini Interactions

ZenLoop sends the URL in an `mcp_server` tool and puts the token in the tool's `headers` as `Authorization: Bearer <token>`. Gemini forwards the header when it lists and calls tools on a Streamable HTTP server. Google also offers credential IDs through its separate Managed Agents integration. [Gemini remote MCP](https://aistudio.google.com/docs/function-calling#mcp) · [Managed Agents credentials](https://aistudio.google.com/docs/agent-credentials#mcp-servers)

Gemini hosted retrieval can defer the entire remote catalog. When ZenLoop owns the connection, Gemini can search the individual functions ZenLoop supplies, or ZenLoop can search the catalog itself and return the matching definitions through client-side retrieval. [Gemini tool retrieval](https://aistudio.google.com/docs/tool-retrieval)

### OpenRouter

ZenLoop uses OpenRouter's Chat Completions endpoint and handles the MCP connection, authentication, and deferred discovery itself. Any MCP token goes directly from ZenLoop to the MCP endpoint. OpenRouter's hosted tool search on its Responses and Anthropic Messages endpoints searches function definitions supplied by the application. The application still runs those functions. [OpenRouter tool search](https://openrouter.ai/tool/tool-search/)

### Other providers

For Inception and TypeSafe, MCP connections stay with ZenLoop. The selected model needs function calling support to use MCP tools.

## Connection and discovery

| MCP connection | Deferred discovery | How it works                                                                                                                                                                    |
| -------------- | ------------------ | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| ZenLoop        | ZenLoop            | ZenLoop reads the server's catalog, helps the agent find tools, and runs the calls. Used when discovery runs in ZenLoop.                                                        |
| ZenLoop        | Provider           | ZenLoop reads the catalog and runs the calls. A supported model provider searches the tool definitions ZenLoop supplies. Some providers can group them by server for discovery. |
| Provider       | Provider           | The provider reads the remote server's catalog, handles discovery, and calls the server.                                                                                        |

Provider connections require a supported direct model and, in Code, host tool placement. Provider-connected tools can be exposed directly while ZenLoop handles discovery for other tools. In Code, set `discovery: provider` for deferred tools on a provider-connected server.

## What the agent sees

**Direct** tools have their full definitions available on the first model request. **Deferred** tools become callable on demand. Attach each MCP server to an agent. Exposure is set once per server and defaults to deferred. The model’s discovery setting applies to its deferred tools. Supported direct models use hosted search by default.

With ZenLoop discovery, the agent can search by MCP server name or description and load matching tools individually. With hosted search, the provider decides what the agent sees before retrieval.

## Access and execution

With a ZenLoop connection, MCP calls go through the normal tool policies, callbacks, and scheduler. With a provider connection, attaching the server to an agent approves all its tools by default. An explicit allowlist narrows access for either connection. Provider connections require a named allowlist when local policy restricts tools. The provider executes calls outside ZenLoop's tool callbacks and scheduler.

[MCP configuration reference](../../../code/03-reference/03-tools/02-mcp-configuration.md)
