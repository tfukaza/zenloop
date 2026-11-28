# Session resources

The session filesystem resolves paths using the working directory and process permissions. Tools receive access to that owned filesystem and must not close it. Readable IDs identify agents, tasks, calls, and messaging objects; they are identifiers rather than authorization tokens. Credential resolution belongs to provider setup and host bindings. Agent snapshots contain independently owned metadata while referenced implementations can remain shared.

[Try the built-in tools](../code/builtin-tools.md) for a file access example.

Zenloop-generated references shown to a model use a name followed by an
adjective, color, animal, and positive counter: `reviewer-calm-blue-otter-1`.
These are identifiers, not secrets or permissions.

## Agent definitions and instances

`Agent.Name` selects a reusable recipe. `Session.Name()` returns its
currently configured name. `Session.ID()` is the immutable identity allocated when
that instance is created. Changing a name, model, tools, or other configuration
does not change the instance's ID. Idle agents keep their identity when resumed.

```go
root := &sdk.Agent{
    Name: "reviewer",
    Parameters: agentctx.AgentParameters{Model: selectedModel},
}
session, err := sdk.NewSession(ctx, root, sdk.SessionConfig{})
if err != nil { return err }
defer session.Close(context.WithoutCancel(ctx))
fmt.Println(session.Name()) // reviewer
fmt.Println(session.ID())   // e.g. reviewer-calm-blue-otter-1
```

The SDK appends this section last in each agent system prompt, after guidance,
metadata, tools, skills, and any task-continuation guidance. Custom prompt and
metadata callbacks cannot omit it.
The default metadata labels the configured name as **Agent definition**.

```xml
<agent-identity>
Your unique agent name is reviewer-calm-blue-otter-1.
Use this exact identifier when referring to yourself.
</agent-identity>
```

Prefixes retain ASCII letters, digits, and underscores, normalize other runs to
dashes, lowercase letters, and stop at 64 bytes. Original definition names remain
unchanged. An unnamed root uses `agent`; an otherwise empty normalized prefix uses
`id`. Generated IDs are safe as filename components and stay below messaging's
128-byte agent identity limit.

## Tool calls, tasks, and messaging

| Reference | Prefix and lifetime |
| --- | --- |
| Agent | Initial definition name; entire instance lifetime |
| Tool call | Tool name; entire invocation lifetime |
| Background tool | Same ID as its tool invocation |
| Agent task | `task`; one admitted task |
| Inbox | `inbox`; one broker registration |
| Channel | `channel`; one channel instance, separately from its configured name |
| Publication | `message`; one publication, shared by its recipient copies |

Callbacks, tool contexts, retained calls/results, events, background notices,
wait/cancel tools, and messaging use the same public identities. Each tool-result
envelope includes `call_id`, including validation failures and structured-result
submissions. Nested sandbox tools receive their own tool-prefixed identities;
sandbox protocol sequence numbers stay private.

Providers still require their native correlation IDs. `model.ToolCall.ProviderID`
retains those separately from public `ID`. Provider adapters calculate
request-only `ToolResult.ProviderID` values without changing public `CallID` or
native replay. Neither provider field appears in ordinary JSON projections.
Native reasoning, signatures, and replay content remain intact. Compaction and
model switches preserve public references for retained exchanges.

Internal session/context bookkeeping IDs, transport tokens, authentication secrets,
and container names retain their existing representation. User content and IDs
owned by external services are not rewritten. Direct low-level broker callers
still supply their own registration identity; SDK-created agents always use the
readable convention.

## Allocation and failure behavior

Standalone sessions and embedded brokers share the process-local `wordid`
authority. It is concurrency-safe and retains bounded per-word-triple counters.
Its uniqueness guarantee ends with the process lifetime.

With the Code broker, sessions reserve IDs through their messaging broker. The broker persists
counter advances before returning a batch; reservation replay returns the same
batch, and reconnects/restarts do not reset counters. The namespace is one Code broker
store. Separate unconnected stores are separate authorities.

Remote-backed allocators cache 32 raw word IDs and attach prefixes locally. They
perform no I/O on cache hits, start no background worker, and never recycle unused
reservations. An exhausted cache performs a cancellable reservation. Authority
failure is an error, never permission to fall back to an independent generator.
The Code broker owns its wire protocol and durable store format.
Incompatible store configurations are rejected without modifying existing data.

Allocation runs outside session/agent locks. Direct admission failure creates no
task or tool. A scheduled task's allocation failure fences that agent, rejects its
pending operations with the allocation error, and emits `SchedulingFailed` rather
than retrying indefinitely. Allocation failure after a model response preserves
usage but does not insert an unassigned tool-call batch or execute those tools.

Custom tools can allocate references through the shared allocator:

```go
id, err := toolCtx.IDs.Next(toolCtx, "artifact")
if err != nil { return result, err }
```

Host code uses `session.NewID(ctx, "artifact")`. Both use the session's authority.
Borrow the allocator; do not replace it with a new generator in a connected session.
The runnable [identity example](../../sdk/examples/identities/main.go) uses a fake model
and requires no API keys.

See [performance measurements](../development/identity-performance.md) for allocation and latency costs.
