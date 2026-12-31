---
slug: sdk/callbacks
api: sdk
aliases:
  - callbacks
---

# SDK callbacks

Callbacks customize configuration, context preparation, model calls, task boundaries, tool execution, and delivery. Before hooks validate operations and after hooks observe their outcomes. Hooks run outside state locks. Tool hooks can overlap, so synchronize shared state. For model, tool, and task progress events, register a tracing processor through `SessionConfig.Tracing`. See [agent tracing](11-agent-tracing.md).

Callbacks are optional typed functions. Set them on `Agent.Callbacks`,
`SessionConfig.Callbacks`, `tool.Definition.Callbacks`, or the broker
configuration. Use `Session.RegisterCallbacks` to add hooks to an open
session. See the runnable [callback example](../../../../../sdk/examples/callbacks/main.go).

| Category | Return | Meaning |
| --- | --- | --- |
| `BeforeTask`, `BeforeModel`, `BeforeTool`, `BeforeCall`, `BeforeDelivery`, `BeforePublish` | `error` | Nil proceeds. An error rejects the operation. |
| Corresponding `After…` callbacks and `AfterClose` | Nothing | Observe the outcome without replacing it or undoing effects. |
| `SystemPrompt`, `FormatDelivery`, `Describe` | `(string, error)` | Return generated text or fail. |
| `ReloadConfig` | `(AgentUpdate, error)` | Resolve a configuration patch from the agent definition during reload. |
| `Configure`, `PrepareContext`, `PreparePublish` | `(value, error)` | Return overrides, notices, or outgoing content. |
| `ShouldDeliver`, `ShouldWake` | `(bool, error)` | False defers/suppresses without an SDK failure. |
| `ReviewTaskResult` | `(TaskReviewDecision, error)` | Zero permits completion; `Continue: true` asks for another turn. |
| `ManageContext`, `ContextEditCallback` | `error` | Edit through their scoped editor; nil means success. |

A nil prompt callback uses the static prompt. The SDK adds the resolved working
directory. A callback can read it from `ctx.Agent.Session.WorkingDir`.
Nil delivery policy permits delivery/wakeup and nil
formatting selects `DefaultFormatDelivery`. Empty prompt/description output
suppresses that text, while delivery formatting must be nonempty. Nil before,
and after hook lists do nothing. Nil task review permits completion.

Agent `BeforeTask`, `BeforeModel`, `BeforeTool`, `BeforeDelivery`, their
corresponding `After…` hooks are typed callback slices. Each list
runs synchronously in declaration order; the first before-hook error rejects the
operation and skips remaining before hooks. All after hooks observe the final
outcome. Nil entries are invalid. Each hook receives independent mutable payload
snapshots. Other agent callbacks and broker callbacks remain single functions.
Define lists in Go before constructing the session; plugins can append their
hooks while assembling the definition. Retained and returned lists are copied,
while closures and their captured application state remain shared.

## Session callbacks

`BeforeTask` and `AfterTask` apply to tasks on the registered session and its
descendants. Agent hooks run first, followed by hooks on the task's session
and then its ancestors, nearest first. Each session invokes hooks in
registration order. The SDK selects `BeforeTask` at admission and
`AfterTask` at completion, so a host can subscribe while a task is active.
The returned function unregisters the callbacks. Hooks already selected can
still run.

```go
unregister, err := session.RegisterCallbacks(sdk.SessionCallbacks{
    AfterTask: []sdk.AfterTaskCallback{func(c sdk.TaskResultContext) {
        fmt.Printf("%s finished task %s (error %v)\n", c.Agent.ID, c.TaskID, c.Err)
    }},
})
if err != nil {
    return err
}
defer unregister()
```

`AfterClose` runs once for the registered session when closing or deletion
ends its lifetime. It reports the agent-owned cleanup outcome and finishes
before the session signals shutdown. The root then releases shared runtime
resources. Register on a child to observe that child's close.

## Tool callbacks

`tool.Definition.Callbacks` provides `Describe`, `BeforeCall`, and
`AfterCall` for an individual tool. An agent's `BeforeTool` gates apply
first. Once they allow a prepared invocation, the tool's `BeforeCall`
hooks can still reject it.

Agent and tool hooks share the `tool.BeforeCallCallback` and
`tool.AfterCallCallback` signatures.

```go
definition.Callbacks.BeforeCall = []tool.BeforeCallCallback{
    func(c tool.CallContext) error {
        if !approved(c.Arguments) {
            return errors.New("Approval is required before publishing this draft.")
        }
        return nil
    },
}
```

A rejection skips the implementation. A foreground call returns the rejection
as tool-error feedback the model can act on. A background call reports the
error through its work outcome. The tool's `AfterCall` and the agent's
`AfterTool` both see the rejection with `Invoked == false` when the tool gate
rejects the call. If the agent gate rejects it first, only the agent's
`AfterTool` runs. Tool outcome hooks receive separate snapshots. The tool's
`AfterCall` runs before the agent's `AfterTool`.

## Identity and ownership

Agent contexts embed `context.Context` and contain an owned `Agent` snapshot.
`ModelCall` is a one-based primary call index.
Tool hook contexts include `CallID`, `ToolName`, business `Arguments`, and a
`WorkID` for background execution. Outcome contexts expose `Err`; use
`ctx.Context.Err()` to inspect cancellation where that field shadows the method.

Agent metadata, usage, and mutable tool-hook inputs are owned snapshots.
Conversation messages, requests, schemas, and native replay are immutable views;
explicit `Input()` builders create editable construction values. Model/tool
implementations and callback captures remain shared and application-owned.
Editors expire when their callback returns.
Callbacks run outside state locks, must honor cancellation, and must not panic.
Shared state needs application synchronization. Tool hooks may run concurrently.
Tracing processors observe diagnostics independently of behavior callbacks; their notifications may overlap across operations.

Do not synchronously wait for your own task, work, delivery reservation, or
owning session shutdown from its callback. Before/after hooks are synchronous;
completion includes after-hook execution. Final hooks run even with a canceled
context. Callback errors identify the stage and preserve local error identity.

## Shared application state

The Go context passed to `sdk.NewSession` is the common ancestor of the root and all descendant agent contexts. The SDK creates a derived context for each agent session and cancels it when that session closes. Each agent also keeps its own conversation. Attach team-scoped data to the backend context with `context.WithValue`. Prompt callbacks and in-process tools can look up that data through their embedded `context.Context`.

Use a private key type to avoid collisions. Attaching a pointer lets the team share one Go object, such as a record of completed reviews. The application synchronizes its reads and writes. Binding a value on a derived context makes it available only to that context and contexts derived from it.

This example takes a configured lead and reviewer. It counts successful reviewer tasks and includes the current count in a per-request notice.

```go
import (
    "context"
    "fmt"
    "sync/atomic"

    "github.com/tfukaza/zenloop/sdk"
)

type reviewStateKey struct{}

type reviewState struct {
    completed atomic.Int64
}

func newReviewSession(ctx context.Context, lead, reviewer *sdk.Agent) (*sdk.Session, error) {
    reviewer.Callbacks.AfterTask = append(reviewer.Callbacks.AfterTask, func(c sdk.TaskResultContext) {
        if state, ok := c.Value(reviewStateKey{}).(*reviewState); ok && c.Err == nil {
            state.completed.Add(1)
        }
    })
    lead.Callbacks.PrepareContext = func(c sdk.ModelCallContext) (sdk.ContextPreparation, error) {
        state, ok := c.Value(reviewStateKey{}).(*reviewState)
        if !ok {
            return sdk.ContextPreparation{}, fmt.Errorf("review state is missing")
        }
        return sdk.ContextPreparation{
            SystemNotices: []string{fmt.Sprintf("Completed reviews: %d", state.completed.Load())},
        }, nil
    }
    lead.Subagents = append(lead.Subagents, reviewer)
    backend := context.WithValue(ctx, reviewStateKey{}, &reviewState{})
    return sdk.NewSession(backend, lead, sdk.SessionConfig{})
}
```

The example creates one state object per team. To share application-wide state, attach the same pointer to each team's backend context. For a callback or tool with a known dependency, you can also pass the pointer directly through a closure or struct field.

The model sees the count in a request-only notice. The Go object stays in the host process. If a remote worker needs the same data, connect it to an application-owned service. The application also owns persistence if the data should survive a restart.

## Live system notices

A feature can register a notice, replace its text, and withdraw it using its
own handle:

```go
notice, err := session.RegisterSystemNotice(sdk.SystemNoticeSpec{
    Key: "review/progress",
    Text: "Review jobs running: 2",
})
if err != nil { return err }
defer notice.Close()
// Call notice.Set as the feature state changes.
```

Keys must be unique among an agent's active registrations. Set empty text to
temporarily hide a notice. Set `CurrentRun: true` to expire the registration when the current run ends.
The default scopes it to the session.
The SDK freezes one snapshot after context preparation. A later edit appears in
a subsequent request. These notices stay outside history, compaction, and
checkpoints. Hosts recreate registrations when restoring a session.

## Lifecycle boundaries

An agent callback pair is captured together at task admission, model-turn resolution,
validated tool admission, or delivery reservation. Reconfiguration affects future
operations; an in-flight operation keeps its original closing callback. Every
entered phase runs its configured after-hook list, including before rejection.
Validation failures before phase admission do not manufacture lifecycle events.

- Task hooks surround admitted task execution. Idle delivery can precede
  `BeforeTask`. Agent and session `AfterTask` hooks receive the same final
  outcome, including checkpoint failures. The task stays busy until those
  callbacks finish.
- Model hooks surround primary generation using the final prepared request.
  `AfterModel.Invoked` distinguishes a rejected request from a provider call.
  It observes provider/protocol errors, not later transcript persistence or
  task-completion decisions. Valid refusal/output-limit stop reasons remain in
  the response; the task handles their meaning afterward.
- Tool hooks surround actual execution after schema/preparation checks.
  `AfterTool` gets owned output and the normalized execution error. Foreground,
  model-launched background, and directly started background tools share this
  path. A background launch receipt is not execution completion. Unknown tools
  and invalid arguments remain ordinary tool feedback without execution hooks.
- Delivery runs `BeforeDelivery`, idle-only `ShouldWake`, `ShouldDeliver`, and
  `FormatDelivery`, then saves history and acknowledges the broker before
  `AfterDelivery`. Its disposition distinguishes delivery, deferral, suppression,
  and failure. `SavedMessages > 0` with an error means history was saved but
  broker finalization failed; retry remains fenced to prevent duplication.

Direct calls to a model or a raw tool implementation do not run SDK lifecycle
hooks. Tool calls through a registry run the tool definition's callbacks.

## Progress for persistent hosts

Supply a native tracing provider through `SessionConfig.Tracing`. It is inherited
by child sessions and remains application-owned. The authoritative event catalog
is exported by `sdk/tracing`; processors observe trace/span start/end and native
diagnostic events. See [agent tracing](11-agent-tracing.md) for JSON recording,
OpenTelemetry export, content controls, and custom processors.

```go
traces, err := tracing.NewProvider(tracing.Config{
    Processors: []tracing.Processor{jsontrace.NewProcessor(os.Stderr)},
})
if err != nil { return err }
session, err := sdk.NewSession(ctx, root, sdk.SessionConfig{Tracing: traces})
```

Register processors before creating sessions. Close borrowing sessions before
flushing and shutting down the provider. Processors do not change runtime behavior
and their failures cannot veto work. A background launch receipt can precede actual
execution completion; the tool implementation span stays open until execution ends.

`AfterTask` gives hosts a detailed task result. `Session.Observe`
coalesces committed-state changes for hosts that refresh a snapshot.

## Configuration and broker boundaries

All agent callbacks, including delivery decisions and formatting, can be replaced
or removed individually through `AgentCallbacksUpdate`. An omitted pointer
preserves the field. For hook lists, a supplied list replaces the entire list and
a supplied empty list clears it. For single callbacks, a pointer to a nil function
removes it. `Configure` is a
per-turn override and cannot replace itself or task/delivery-scoped hooks. Use
`Session.Update` for those changes. Session delivery limits and the global idle
wakeup disable switch remain construction-time settings.

`ReviewTaskResult` runs after pending work has drained. Its `Feedback` applies
only when `Continue` is true and becomes next-request-only system guidance.
It can queue work but cannot wait for that work from inside the callback.

Broker callbacks remain broker policy. Embedded messaging invokes them locally;
the Code broker invokes them in the service. They receive broker identities, not SDK agent
objects. Authorized publication enters the lifecycle, then runs `PreparePublish`,
final validation/default urgency resolution, `BeforePublish`, commit, and
`AfterPublish`. The closing observer sees preparation and commit failures too.
Invalid/unauthorized input and cached IPC replay do not repeat this phase.
Observers are not durable subscriptions and carry no crash-recovery guarantee.
Remote custom handler error identity is retained locally; the service sees text.

`ResolveModel` in the coding harness constructs/selects models during loading or
reload. Its `(context.Context, ModelDefinition)` input is intentional: no runtime
agent necessarily exists. Credential sources and required tool handlers likewise
remain separate interfaces rather than optional lifecycle hooks.

Measured costs and reproduction commands are in the
[callback and scheduler measurements](../../../../benchmarks/callbacks/README.md).

## Scheduling

Idle-delivery work has one transient worker per eligible agent, registered with
both agent and session ownership. A blocked callback cannot hold the session
coordinator. Notifications are coalesced, and each agent retains an exclusive
reservation until delivery finishes. Deferred work is reconsidered on a new
arrival, an eligible task boundary, or an explicit delivery check; no polling or
permanent idle worker is introduced. Deletion and shutdown join owned workers.

## Observe lifecycle callbacks

Run from the repository root to see a tool reject a call before execution
and a session report its task outcome. The example uses a deterministic model
and needs no credentials.

```sh
go run ./sdk/examples/callbacks
```

[Example source](../../../../../sdk/examples/callbacks/main.go).
