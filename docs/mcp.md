# MCP and deferred tools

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

Build the CLI with `-tags zenloop_mcp` or `-tags zenloop_all` and configure
`.zenloop/config.yaml`:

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
acquire a complete catalog stops startup. CLI initialization is bounded to 30 seconds. Excluded builds reject MCP configuration.

The agent gets short server summaries, without hidden schemas. Search is optional;
`load_tools` is required before deferred native calls. Explicit disabling and policy
remain authoritative. Authorized sandbox calls and schema inspection do not require
native loading; there is no default sandbox runtime.

## Execution and limitations

MCP tools default to foreground execution. Host execution policies use the normal
scheduler and background helpers. Model-choice MCP arguments are nested under
`arguments`, beside the optional scheduling `background` flag, avoiding collisions
with remote business arguments. Waiting does not cancel work; cancellation cannot
reverse remote effects. Failed calls are not automatically replayed.

Results retain protocol data separately from ordered model-facing text. Images and
binary resources are retained with textual omission notices; native image delivery
belongs to Phase 3. HTTP JSON and SSE events are bounded to 8 MiB; upstream stdio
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

## Initial measurements

On the development M4 Mac (darwin/arm64), ordinary CLI binaries were 29,827,106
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
together. The existing business-data limit remains 1 MiB, with bounded allowance
for the result envelope; content also counts toward transport limits.

Run the deterministic stdio example with `go run ./examples/mcp`.
