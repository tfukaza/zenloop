---
slug: sdk/background
api: sdk/work
aliases:
  - background-work
---

# Background work

Background execution separates invocation from completion. A work handle exposes identity and status; controllers provide lifecycle control. Completion is delivered according to SDK scheduling and delivery policy. Choose run or session lifetime consciously and bound concurrency. A caller timing out while waiting does not necessarily stop the underlying session-owned operation.

## Background work APIs

| API | Behavior |
| --- | --- |
| `tool.WithExecution` | Selects how a tool can be scheduled. |
| `Session.StartTool` | Starts a tool invocation from host code and returns a `*ToolRun`. |
| `work.Handle` | Reports work identity and status. Concrete handles can expose additional controls. |
| `background.BackgroundTools()` | Exposes optional model-facing wait, list, and cancellation tools. |

ZenLoop's SDK owns background tool executions and child sessions. The same
session owns their filesystem access, cancellation, retained handles, and cleanup.
Agents retain independent conversations. Model/tool implementations and callback
captures still follow their shared concurrent-use contracts.

## Tool execution policies

Go callers can configure any supported tool using a wrapper:

```go
tests, err := tool.WithExecution(shell.Shell{}, tool.ExecutionOptions{
    Mode: tool.ModelChoice,
    Lifetime: work.SessionLifetime,
    Timeout: 15 * time.Minute,
})
if err != nil { return err }
root := &sdk.Agent{
    Name: "coder",
    Parameters: agentctx.AgentParameters{Model: codingModel},
    Tools: append([]tool.Tool{filetools.ReadFile{}, tests}, background.BackgroundTools()...),
    Subagents: []*sdk.Agent{reviewer},
}
```

Unwrapped tools use `ForegroundOnly`. `BackgroundOnly` always returns a retained
handle immediately. `ModelChoice` adds a Boolean `background` argument to the
advertised schema; omission means foreground execution. The SDK validates and
removes that scheduling argument before passing business arguments to the tool.
A conflicting `background` property or unsupported root schema composition is an
error. Set `ModelChoosesLifetime: true` on a standard tool to offer an optional
`lifetime` argument for background calls. It accepts `"run"` or `"session"`,
and omission or `null` uses the tool's configured lifetime. Strict provider
schemas may require sending `null` explicitly. The SDK rejects a run or session
selection on a foreground call and strips scheduling arguments before execution. Original model arguments
and native provider replay remain unchanged.

`Timeout: 0` inherits the invoking agent's `ToolTimeout`. Explicit positive
values override it. Session-lifetime work survives a completed or canceled run. Run-lifetime work stops when its launching session run ends. Neither lifetime
survives session shutdown. Deleting the root ends the session and joins its
subtree; deleting only a child does not end the session. A wait deadline limits waiting without canceling work.

## Subagents and controls

Declaring `Subagents` advertises the asynchronous `spawn_agent` tool. It resolves
only an available definition from the invoking turn's captured configuration and
returns the child agent ID. Each child has an independent conversation. Host code can inspect the retained roster and look up a child session by ID.
Host callers can prepare idle child sessions with `PrepareChildren` and start
each child explicitly. See [deterministic orchestration](../../04-guides/01-deterministic-agent-teams.md).

`background.BackgroundTools()` returns a fresh slice containing `WaitTool`,
`WaitAgent`, `ListBackground`, and `CancelBackground`. Each tool remains available
individually. These controls access only work directly invoked by their calling
agent; the host SDK can inspect the session. Wait tools return status, while
completion messages deliver output once. Pass `agent_id` to `wait_agent`. It waits for the child's current run.
Use a tool run ID with `wait_tool`.

Runtime-wide limits default to four active background tools and sixteen
retained subagent sessions. Creating a child or fork consumes one place.
Deleting it frees that place. Changing the limit affects new creation while
existing sessions remain available to run.

## Results and continuation

A request-only `<background-work>` notice lists the current agent's directly
invoked active work. It is rebuilt before requests, contains no completed work,
and does not enter conversation history.

Each tool completion and each child's final answer is delivered once as an
escaped `<background-result>` message. Child answers are attributed by agent ID. Delivery respects complete tool-call/result units
and context-editing scopes. An active agent sees the completion at a safe
boundary. By default, an idle parent that has already run can resume when a
child replies. Set the parent's `AgentParameters.ResumeOnChildReply` to
`new(false)` to record answers while keeping it idle. Several available
results can be delivered together.

Explicit cancellation suppresses automatic continuation until a new explicit
start. Work follows its configured lifetime independently. Failed histories are
not silently repaired or retried; pending results remain retained for inspection.

## Coding harness

Agent YAML and Markdown frontmatter can select built-in management tools and
configure execution policies:

```yaml
tools: [read, bash, wait_tool, wait_agent, list_background, cancel_background]
execution:
  bash:
    mode: model-choice
    lifetime: session
    timeout: 15m
subagent_lifetime: session
subagents: [reviewer]
```

Modes are `foreground-only`, `background-only`, and `model-choice`. Lifetimes are
`session` and `run`. Policies inherit from `.zenloop/config.yaml`, with child
entries overriding individual fields. Inherited policies for unselected tools are
ignored. Root-only Go and CLI overrides retain their existing precedence. The
harness's default shell permits model choice; file operations and management
controls run in the foreground. Policies and definitions captured by active work
are unaffected by reload.

The CLI waits for background work and automatic continuations before reporting
its final result. It prints the latest root answer and aggregates run statistics
through an application-owned observer. Use `--max-background-tools` and `--max-subagents` to
configure admission limits. An interrupt shuts down the owning session.

`Session.WaitIdle(ctx)` waits for current session work without canceling it.
`Session.Close(ctx)` closes admission, cancels all owned work, joins cleanup, and
then closes resources. The SDK application chooses when to close; closing directly
after the initial task ends intentionally cancels remaining background work.

State retention is in RAM. Inter-agent steering, durable restoration, automatic
retention policies, and OS isolation are separate features.

## Progress and waiting

A turn ends after foreground tool results or background-launch receipts are
committed. Observe it through a native tracing processor and `tracing.EventTurnEnd`.
Background tool implementation spans track the actual execution lifetime, which can extend beyond that turn.
Use `Session.Wait` for the session's latest answer, `Session.WaitIdle` to
settle current work, and `Session.WaitClosed` for full session shutdown. A retained
idle root keeps the last wait pending until shutdown is requested.

## Run background work

Set `OPENAI_API_KEY` and run from the repository root. The host starts a file read and waits on its work handle, then starts an agent task that reads the same file.

```sh
go run ./sdk/examples/background
```

[Example source](../../../../../sdk/examples/background/main.go).
