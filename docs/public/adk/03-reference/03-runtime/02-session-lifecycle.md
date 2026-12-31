---
slug: sdk/lifecycle
api: sdk/work
aliases:
  - agent-lifecycle
---

# Session lifecycle

Session.Wait returns the conversation’s latest result after its subtree settles. WaitClosed and Done observe completed shutdown. Close requests shutdown and joins cleanup. A wait context limits only that caller’s wait. Root and child sessions have the same API; child shutdown leaves siblings and shared resources alive.

## Lifecycle APIs

| API | Behavior | Requests shutdown? |
| --- | --- | --- |
| `session.Start(prompt)` | Starts a run on an available agent or resumes a stopped agent | No |
| `session.Stop()` | Requests cancellation of the current run and permits a later explicit start | No |
| `session.Cancel()` | Requests shutdown and returns immediately | Yes |
| `session.Wait(ctx)` | Its subtree settling; returns this conversation's latest result | No |
| `session.WaitIdle(ctx)` | Current subtree work settling without returning an answer | No |
| `session.WaitClosed(ctx)` | Subtree shutdown and owned cleanup | No |
| `session.Done()` | A channel closing after shutdown cleanup | No |
| `session.CleanupError()` | Current cleanup errors from the retained subtree | No |
| `session.Close(ctx)` | Subtree shutdown and owned cleanup | Yes |

Root and child conversations use the same `Session` API. Each retains its identity,
configuration, conversation, and latest result after successful work. Related
sessions share scheduling, work limits, a filesystem, and messaging resources.
Idle conversations do not poll or invoke the model without work.

```go
if err := session.Start("Review the project."); err != nil {
    return err
}
result, err := session.Wait(ctx)
if err != nil {
    return err
}
fmt.Println(result.Text)

if err := session.Start("Summarize the risks."); err != nil {
    return err
}
_, err = session.Wait(ctx)
return err
```

## Agent and session states

Every agent instance is a `Session`. The root session also owns the shared runtime.
`Snapshot().Status` reports the agent's lifecycle, with an open agent's activity
derived from its current run.

```mermaid
stateDiagram-v2
    accDescr: An unassigned or stopped session can start running. An open session alternates between running and idle. Stop passes through stopping. Close and delete end the subtree.
    [*] --> Unassigned
    Unassigned --> Running: Start
    Running --> Idle: run completes
    Idle --> Running: next assignment
    Running --> Stopping: Stop
    Stopping --> Stopped: run exits
    Stopped --> Running: Start
    Running --> Failed: fatal error
    Running --> Closing: Close or Cancel
    Idle --> Closing: Close or Cancel
    Idle --> Deleting: Delete
    Closed --> Deleting: Delete
    Closing --> Closed: cleanup finishes
    Deleting --> Deleted: subtree removed
```

| Status | What it means |
| --- | --- |
| `unassigned` | The conversation exists and has yet to start its first run. |
| `running` | An open session is processing an assignment. |
| `idle` | An open session has finished its run and can take more work. |
| `stopping` | `Stop` has requested cancellation of the current run. |
| `stopped` | The canceled run has ended. An explicit `Start` resumes the session. |
| `failed` | A fatal error fenced new runs. The conversation remains inspectable. |
| `closing` → `closed` | The subtree is ending or has released its resources. The conversations are retained. |
| `deleting` → `deleted` | The subtree is ending or has been removed from the runtime tree. |

`Stop` leaves the session available for a later restart. `Cancel` requests
subtree shutdown, and `Close` also waits for cleanup. Closing the root joins
the entire tree before releasing runtime resources. An interrupted run restored
from a checkpoint is terminal. Its session can accept a new start.

Retirement is an internal phase for a child configured to close or delete after
a run. It usually appears as `idle` in snapshots because its run has ended,
but the child refuses new work until the parent records its final answer and
the configured shutdown begins. See [after a run ends](#after-a-run-ends).

## Preparing and starting children

- **From Go**, call `PrepareChildren` with the declared recipe names and initial
  instructions. Each request creates a separate child conversation. Call
  `Start` on each child you want to run. On the first start, an empty instruction
  uses the child's prepared instruction. The parent and children can start and
  run independently, subject to their lifecycle. A failed parent still rejects
  a child's direct start.
- **From a model turn**, `spawn_agent` creates and starts a child and returns its
  agent ID. The parent can keep running or call `wait_agent` to wait for that
  direct child. Its final answer arrives through the normal conversation path.
- **For child-first workflows**, prepare the selected children with
  `SpawnRequest.RecordOnly`. Their answers enter the parent history without
  waking an idle parent, so the host can wait for the reviews and then start the
  lead. See [deterministic orchestration](../../04-guides/01-deterministic-agent-teams.md).

`WorkLimits.MaxSubagents` counts all retained children in the runtime tree,
including prepared, idle, hibernated, and closed sessions, as well as forks.
Creation reserves space before initialization. Deletion frees space. Existing
agents can start runs when their own lifecycle and conversation allow it.

## Runs and turns

A **run** processes one stretch of work in a session. A **turn** includes one
model call and its foreground tools. The SDK keeps the latest run result on its
owning session until another run starts or the session is deleted.

`Wait` leaves the conversation open. Repeated waits return the retained result
until more work completes. An unstarted session returns `ErrNotStarted`. The wait covers current work, including child completion delivery and automatic
summaries; later input can start more work. `WaitIdle` settles while work is
held that nothing can take yet: messages or finished background work waiting
for a prepared child's first task, and messages waiting for a conversation that
an edit left invalid. Unrelated siblings do not delay a
child's wait. A parent's wait reports the parent's outcome. Each child with a final answer
delivers that answer to its parent as a conversation message. A child that
finishes without an answer has no report to send.

Wait-context cancellation affects only that waiter and returns no partial result.
`Stop` pauses automatic continuation until an explicit
`Start`. Failed conversations retain inspection state and reject new starts.

A background result that cannot be recorded, because the checkpoint sink or
the transcript refuses it, fails the conversation. The runtime does not retry:
`WaitIdle` and `Wait` settle, queued operations are rejected with
`ErrAgentFailed`, and the unrecorded result stays with the agent instead of
being dropped. `Close` tries the recording once more and reports the failure.

## Closing a subtree

`Cancel` permanently closes admission and requests cancellation without waiting.
`Close` additionally joins cleanup. `WaitClosed` joins the same shutdown without
requesting it. `Done` signals that cleanup has finished. The root's channel
also waits for shared runtime resources to be released. A wait timeout does
not stop cleanup.

Admission closes as soon as `Cancel`, `Close`, or `Delete` is requested, before
cleanup finishes. Every operation on a closed agent or its descendants then
reports `ErrSessionClosed`, for a closed child exactly as for a closed session:
starts, submissions, context edits, delivery, messaging, tool starts, spawns,
and forks. A rejected context edit does not invoke its callback. An ended
agent has no inbox, so `Inbox()` returns an empty ID. `SystemNotice.Set` on an
ended agent reports the same lifecycle error, and `SetWorkLimits` and `NewID`
report `ErrSessionClosed` from the moment the backend context ends. Work queued
behind a task that the ending cancels is rejected with the lifecycle error.

Closing a child cancels its descendants but leaves its parent, siblings, and
shared resources alive. Closing the root also releases shared runtime resources
after owned work finishes. Host-owned brokers remain open. Backend-context
cancellation starts root shutdown automatically.

```go
// Safe to request from a callback; join shutdown from the host goroutine.
session.Cancel()
return session.WaitClosed(ctx)
```

Never synchronously join shutdown from a tool or callback inside the subtree
being closed. Cleanup must join that execution. Closing preserves conversation
history and the latest local result. The closed agent's history and transcript
also record outcomes for the background tools it cancels.

Execution errors are returned by `Session.Wait`. `CleanupError()` walks the retained
subtree and joins cleanup errors recorded by the agents that encountered them.
`Close` and `WaitClosed` include those errors and the outcome of any deletion
they joined. Root shutdown also reports shared failures such as a checkpoint
sink or workspace close failure. `WaitIdle` and `Wait` settle current activity
and omit cleanup failures.

## Explicit deletion

`agent.Delete(ctx)` permanently deletes the agent and its descendants. Admission
closes for the whole subtree before cancellation. Deletion cancels and joins tasks,
tools, callbacks, context editors, inbox watchers, and initializing children. It
unregisters inboxes, removes agent-owned transcript files, releases runtime state,
and removes agents from the session roster and lookup. Workspace files remain.

The context limits waiting only. Once deletion is accepted, it continues after a
wait timeout. Another `Delete` call can join cleanup while it is in progress.
After removal, `Delete` succeeds immediately and the agent's cleanup errors
are gone from tree queries. Deletion logs those failures with the agent ID and
queues an `agent_cleanup` background result for a parent that can still receive
it before removing the child. The parent can read that summary asynchronously.

Deleted-agent operations reject further work with `sdk.ErrAgentDeleted`;
on a deleted child of an open session this includes `PrepareChildren`,
`Fork`, `Observe`, and `RegisterSystemNotice`. While the session is open,
`Close` and `Delete` may overlap on one agent: both complete and the agent ends
deleted. Once the session has closed, `Delete` returns `ErrSessionClosed` and
the agent stays closed with its state retained.
After the session closes, by root deletion or in any other way, session-scoped
admission reports `ErrSessionClosed` even on a deleted agent: `EditContext`,
`PrepareChildren`, `Fork`, `Observe`, `RegisterSystemNotice`, `NewID`,
and `SetWorkLimits`. Identity and deletion status remain
inspectable, while runtime inspection is empty. Issued background tool handles retain their terminal results.

Do not synchronously wait for deletion from a callback or tool belonging to the
subtree being deleted: cleanup must join that execution. Deleting the root also requests session shutdown. New session admission fails
with `ErrSessionClosed`; use `Session.WaitClosed` to join deletion and session cleanup.
Deleting a child alone leaves the session alive.

## After a run ends

Set `agentctx.AgentParameters.RunEnd` to choose what happens after a run.
`RunEndIdle` is the default and keeps the conversation available after success.
`RunEndClose` shuts down the session and keeps its conversation.
`RunEndDelete` shuts down and removes the session and its descendants.
The close and delete actions apply on completion, failure, and cancellation.

In `.zenloop/config.yaml` or agent YAML frontmatter:

```yaml
run_end: delete
```

Valid values are `idle`, `close`, and `delete`. An explicit `idle` overrides
an inherited action. The last resolved configuration for the run is used.
A child with a final answer waits for that answer to be recorded in its parent's
conversation before automatic shutdown. A failed recording leaves the child
available for inspection. A run without a final answer can shut down as soon as
execution ends.

`Session.WaitClosed` joins automatic shutdown. `Session.WaitIdle` waits for
delivery and cleanup work within its subtree.
Use `Session.RegisterCallbacks` with an `AfterTask` hook to collect results
from the session and its descendants, including sessions that delete themselves.
The recorded answer is part of the parent's conversation. Callers joining
deletion can receive its cleanup error.

## Observe progress

Set `OPENAI_API_KEY` and run from the repository root. The example watches session events while a task is active and waits separately for its result.

```sh
go run ./sdk/examples/progress
```

[Example source](../../../../../sdk/examples/progress/main.go).
