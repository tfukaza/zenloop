---
slug: mcp
api: sdk/mcp
---

# MCP configuration

Register endpoints under `mcp.servers`. Attach servers under an agent's `mcp_servers` list or under shared agent defaults. Each attachment controls exposure for all of its permitted tools.

| Setting | Behavior |
| --- | --- |
| `mcp.servers.<name>.command` and `args` | Launches a local stdio server. |
| `mcp.servers.<name>.url` and `headers` | Connects to an HTTP MCP endpoint. |
| `mcp.servers.<name>.credential` | Supplies a bearer token from an environment variable or the OS keychain. |
| `mcp.servers.<name>.connection` | Defaults to `zenloop`. Set `provider` to delegate the connection to a supported provider using a reachable HTTPS endpoint. |
| `mcp_servers[].exposure` | Defaults to `deferred`. Set `direct` to expose the server's tools upfront. |
| `mcp_servers[].allowed_tools` | Limits exposure to these original MCP tool names. Omit it for all tools. An empty list exposes none. |

## Connection and discovery

The model's discovery setting applies to every deferred attachment. Supported direct models use hosted search by default. With a ZenLoop connection, ZenLoop reads the catalog and runs tool calls, including when the provider handles discovery. With a provider connection, the provider reads the catalog and runs tool calls outside ZenLoop's callbacks and scheduling. A deferred provider connection requires hosted discovery. Choose a ZenLoop connection to use ZenLoop search, or set `exposure: direct`.

Agent and session tool policies still apply. Provider connections under a restrictive tool policy require `allowed_tools` so ZenLoop can check the names before dispatch. Provider tool policy keys use `mcp/<server>/<tool>`. ZenLoop-connected calls use canonical SDK tool names. Credentials can rotate while server attachments and exposure stay fixed for the session.

## Go hosts

Call `mcp.Connect`, get the connected catalog with `client.Server(name)`, and use its name, description, tools, and helpers to build an `sdk.MCPServer` for `sdk.Agent.MCPServers`. Set `Direct` or `AllowedTools` on the attachment when needed. Keep the client open until dependent sessions and work finish. For a provider connection, create an `sdk.MCPServer` with a `Name`, `URL`, and an optional bearer-token resolver in `Token`.

## Code CLI configuration

Configure `.zenloop/config.yaml`. For host execution, build the CLI with
`-tags zenloop_mcp` or `-tags zenloop_all`:

```yaml
mcp:
  servers:
    notes:
      command: python
      args: [notes_server.py]
      description: Search and maintain notes
    reference:
      url: https://example.com/mcp
      credential:
        source: env
        variable: REFERENCE_MCP_TOKEN
root:
  mcp_servers:
    - name: notes
      exposure: direct
    - name: reference
      exposure: direct
  tools: [read, write, edit, bash, search, glob]
```

This CLI example exposes both servers directly. For deferred MCP tools, use a
model with provider discovery or supply `tool_search` through Code’s Go host
bindings. [Deferred tool discovery](../../../adk/03-reference/01-capabilities/02-deferred-tool-discovery.md)

## Remote credentials

For an environment credential, set the configured variable in the Code host environment. For a keychain credential, set `credential: {source: keychain}` and enter the bearer token with `zlc auth login mcp:reference --cwd .`. Use the same account and directory with `authorize` or `logout`. The keychain entry is scoped to the configured server name and endpoint.

Code resolves the token on each request. A gateway that serves MCP can be the configured `url`. Managed authentication requires HTTPS except on literal loopback and rejects redirects. Literal headers are still supported and can carry custom authentication. Choose one source for the `Authorization` header.

Host stdio servers inherit the host environment, including any exported MCP token
variables. Set `env` for server-specific variables and `cwd` to override the
session directory. Go hosts can supply a custom HTTP client.
The CLI owns connections and closes them after sessions. Failure to connect or
acquire a complete catalog stops startup. CLI initialization is bounded to 30 seconds. Host builds without the MCP tag reject MCP configuration.

With `--tool-container`, the worker image provides the MCP adapter independently
of the host CLI build tags. Put the stdio command and dependencies in the image
or project, and remove HTTP server entries and headers. The worker starts the
command during catalog discovery. It inherits the container environment and
the configured `env`; its default working directory is `/workspace`. For an
MCP server that needs an external account, use a [gateway-backed connector](../../04-guides/02-gateway-backed-connectors.md)
in its own container. The host CLI needs `zenloop_mcp` or `zenloop_all` to connect
to the gateway-backed connector. See [MCP connectors](../../02-architecture/04-containerization/04-mcp-connectors.md)
for the placement and credential boundaries.

The optional MCP startup section lists server summaries. On the portable path,
use `load_tools` before making a native call to a deferred tool. Supported direct
providers can retrieve deferred tools through native search. Explicit disabling
and policy apply to discovery and execution. On the host, an explicitly configured Code sandbox can
call authorized MCP tools and inspect their schemas before native loading.
The managed offline Python bridge exposes its supported coding tools only.

## Execution and limitations

MCP tools default to foreground execution. Execution policies use the normal
scheduler and background helpers. Model-choice MCP tools take their business
arguments under `arguments`, beside the optional scheduling flag `background`.
This applies to direct and managed worker connections. Waiting does not cancel work. Cancellation cannot reverse remote
effects. Failed calls are not automatically replayed.

Results retain protocol data separately from ordered model-facing text. Supported images can be delivered when image input is enabled. Unsupported binary
content is retained with textual omission notices. HTTP JSON and SSE events are bounded to 8 MiB; upstream stdio
frames are bounded to 16 MiB and retained adapter results to 8 MiB. Oversized results
fail explicitly. Configured HTTP headers are injected only at the configured origin.

Resources and prompts use explicit server identities. They are data, do not replace
system instructions, and are not mounted at `skills://` or `docs://`. MCP catalogs
are fixed until clients are replaced. Resource/config reloads do not reconnect them.
Interactive OAuth, elicitation, sampling, legacy SSE, and MCP Apps are unsupported. Input-required requests fail without waiting for a human.

## Tool results

Low-level tools now return `tool.Result{Data: ..., Content: ...}`. `Data` remains a
JSON object validated against the tool output schema. Optional `Content` is an
ordered slice of `model.ContentPart{Text: ...}` used for model presentation. A nil
slice preserves existing JSON rendering; an explicitly empty slice suppresses
that rendering. Result data and presentation are snapshotted at ownership
boundaries. Typed `Run` methods returning ordinary objects remain supported by
generated adapters.

Code programs use `tools.call` for business data, `tools.call_result` for full data
and content, and `tools.describe` for authorized schemas. Intermediate results do
not automatically become model context.
