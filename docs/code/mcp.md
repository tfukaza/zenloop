# MCP configuration

Connect MCP servers, discover their tools, and control when tool schemas are exposed to the model.

Zenloop distinguishes tool registration, native exposure, and invocation. Immediate
implementations belong in `sdk.Agent.Tools`; deferred implementations belong in
`DeferredTools`. Both use the same capability policy and execution infrastructure.

When permitted deferred tools exist, `search_tools` and `load_tools` are conditional
framework tools. Search returns names, descriptions, sources, and loading state,
without schemas or activation. Empty filters list candidates. Load accepts canonical
names directly: a skill or prompt can name a tool without requiring a prior search.
A load request validates every name, queues the whole set atomically, and exposes
schemas after the current tool batch. Invoking a newly loaded tool in that batch
fails. Loading is idempotent and local to the agent. Removing or disabling a tool
clears its loaded state.

## Optional MCP adapter

Import `github.com/tfukaza/zenloop/sdk/mcp` to connect external servers explicitly:

```go
client, err := mcp.Connect(ctx, map[string]mcp.ServerConfig{
    "notes": {Command: "python", Args: []string{"notes_server.py"}},
})
if err != nil { return err }
defer client.Close() // after dependent sessions and background work finish
agent.DeferredTools = client.Tools()
```

Clients acquire tool catalogs before returning and share concurrent connections.
They expose tools and resource/prompt helpers as ordinary tools. Canonical names
include server/tool identity and a stable hash, within the 64-character limit.
Search reports those exact names. `tool.Implementation(t)` supports adapter
`Source()` and `RemoteDefinition()` inspection without provider dependencies.

Code hosts provide connected clients in `code.Bindings.MCP`. Configured MCP tools
default to deferred exposure; selecting their canonical names in `tools` exposes
them immediately. Ordinary host tools defer only when explicitly selected with
`deferred_tools`. Compiled support alone creates no connections.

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
      headers:
        Authorization: "Bearer configured-token"
root:
  tools: [read, write, edit, bash, search, glob]
```

Stdio accepts `env` and `cwd`; relative cwd resolves from the session directory.
Headers are literal configuration values; Go hosts can supply an HTTP client.
The CLI owns connections and closes them after sessions. Failure to connect or
acquire a complete catalog stops startup. CLI initialization is bounded to 30 seconds. Host builds without the MCP tag reject MCP configuration.

With `--tool-container`, the worker image provides the MCP adapter independently
of the host CLI build tags. Put the stdio command and dependencies in the image
or project, and remove HTTP server entries and headers. The worker starts the
command during catalog discovery. It inherits the container environment and
the configured `env`; its default working directory is `/workspace`. For an
MCP server that needs an external account, use a [gateway-backed connector](mcp-connectors.md)
in its own container. See [tool call workers](../sdk/tool-workers.md#where-mcp-runs)
for placement and ownership.

The agent gets short server summaries, without hidden schemas. Search is optional;
`load_tools` is required before deferred native calls. Explicit disabling and policy
remain authoritative. On the host, an explicitly configured Code sandbox can
call authorized MCP tools and inspect their schemas before native loading.
The managed offline Python bridge exposes its supported coding tools only.

## Execution and limitations

MCP tools default to foreground execution. Execution policies use the normal
scheduler and background helpers. For a direct MCP adapter, model-choice MCP
arguments are nested under `arguments`, beside the optional scheduling flag
`background`. An MCP tool proxied through the managed worker uses the generic
worker tool wrapper, which adds the scheduling flag at the top level and
rejects model-choice configuration if the MCP schema already defines
`background`. Waiting does not cancel work. Cancellation cannot reverse remote
effects. Failed calls are not automatically replayed.

Results retain protocol data separately from ordered model-facing text. Supported images can be delivered when image input is enabled. Unsupported binary
content is retained with textual omission notices. HTTP JSON and SSE events are bounded to 8 MiB; upstream stdio
frames are bounded to 16 MiB and retained adapter results to 8 MiB. Oversized results
fail explicitly. Configured HTTP headers are injected only at the configured origin.

Resources and prompts use explicit server identities. They are data, do not replace
system instructions, and are not mounted at `skills://` or `docs://`. MCP catalogs
are fixed until clients are replaced. Resource/config reloads do not reconnect them.
Interactive OAuth, elicitation, sampling, legacy SSE, MCP Apps, and provider-hosted
MCP are unsupported. Input-required requests fail without waiting for a human.

## Result API cutover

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

## Historical measurements

Before managed connectors were linked into Code, CLI binaries on the M4 Mac (darwin/arm64) were 29,827,106
bytes without MCP and 32,581,474 bytes with `zenloop_mcp`: a 2,754,368-byte increase.
A single-sample stdio benchmark measured retained host Go heap deltas of roughly
103 KB, 1.53 MB, and 14.41 MB for 0, 100, and 1,000 remote tools, respectively,
including five helper adapters. Allocation traffic was roughly 0.54 MB, 12.10 MB,
and 115.79 MB. These measurements include schema compilation and client catalogs,
exclude the external server process, and are not memory guarantees.

Reproduce the client measurement with:

```sh
go test ./sdk/mcp -run '^$' -bench BenchmarkMCPCatalogMemory -benchtime=1x -count=1
```

Python/node server RSS is additional and depends on that server. It is intentionally
excluded from the client heap metric; measure each production server separately.

The toolworker transport now uses protocol version 3: its result payload serializes
`tool.Result`, including content, instead of only raw business data. Code server
work outputs likewise serialize the complete result. Update worker/agent binaries
together. The default worker payload limit is 1 MiB for business data and model-facing
content combined. Managed Code workers use an 8 MiB limit.

Run the deterministic stdio example with `go run ./sdk/examples/mcp`.
