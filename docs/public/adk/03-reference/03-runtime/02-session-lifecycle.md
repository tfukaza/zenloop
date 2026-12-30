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
| `session.Start(prompt)` | Admits a new task on an idle session | No |
| `session.Cancel()` | Requests shutdown and returns immediately | Yes |
| `session.Wait(ctx)` | Its subtree settling; returns this conversation's latest result | No |
| `task.Wait(ctx)` | One specific retained assignment | No |
| `session.WaitIdle(ctx)` | Current subtree work settling without returning an answer | No |
| `session.WaitClosed(ctx)` | Subtree shutdown and owned cleanup | No |
| `session.Done()` | A channel closing after shutdown cleanup | No |
| `session.Close(ctx)` | Subtree shutdown and owned cleanup | Yes |

Root and child conversations use the same `Session` API. Each retains its identity,
configuration, conversation, and task records after successful work. Related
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

## Preparing and starting children

`Spawn` prepares child sessions and stores their initial instructions without
calling models. `Start` admits the parent, recursively starts its never-started
prepared descendants, and lets siblings run concurrently. Each parent waits for
its participating children before making its own model call. Completed children
are not restarted, and already running children are joined. When hibernation is
configured, `Start` restores each hibernated agent it starts, itself included,
from its saved context. Queue and work-capacity limits are checked before any
agent is woken, so a start those limits reject reads nothing. A start that fails
after waking agents, such as a failed read partway, leaves the woken agents
resident but without a task; a retried `Start` starts them.

A child's direct `Start` returns `ErrParentNotStarted` until its parent has
successfully started. Afterward, direct follow-ups are allowed while the parent
is healthy and open: a failed parent rejects a child's `Start` with
`ErrAgentFailed`. Work queued with `Submit` on a child that has already started
is still admitted and runs under a failed parent. Invalid recursive starts fail
without partially launching work. Declared `Agent.Subagents` recipes are choices, not automatically created
conversations.

The model-facing `spawn_agent` tool creates and starts children immediately during
an active parent task. Its completion notifications retain their normal behavior.
See [deterministic orchestration](../../04-guides/01-deterministic-agent-teams.md) for the host API.

## Task, turn, and session boundaries

A **task** is one assignment. A **turn** is one model call and its foreground tools.
A session can execute multiple tasks over its lifetime. Task records remain
available for task-specific inspection and cancellation; ordinary orchestration
uses the session directly.

`Wait` leaves the conversation open. Repeated waits return the retained result
until more work completes. An unstarted session returns `ErrNotStarted`. The
barrier covers current work, including child completion delivery and automatic
summaries; later input can start more work. `WaitIdle` settles while work is
held that nothing can take yet: messages or finished background work waiting
for a prepared child's first task, and messages waiting for a conversation that
an edit left invalid. Unrelated siblings do not delay a
child's wait. Child failures are visible in their own results and parent
notifications; a parent's wait reports the parent's outcome.

Wait-context cancellation affects only that waiter and returns no partial result.
Task-specific cancellation pauses automatic continuation until an explicit
`Start`. Failed conversations retain inspection state and reject new starts.

A background result that cannot be recorded, because the checkpoint sink or
the transcript refuses it, fails the conversation. The runtime does not retry:
`WaitIdle` and `Wait` settle, queued operations are rejected with
`ErrAgentFailed`, and the unrecorded result stays with the agent instead of
being dropped. `Close` tries the recording once more and reports the failure.

## Closing a subtree

`Cancel` permanently closes admission and requests cancellation without waiting.
`Close` additionally joins cleanup. `WaitClosed` joins the same shutdown without
requesting it. `Done` signals that cleanup has finished. Repeated shutdown waits
return the retained cleanup error. A wait timeout does not stop cleanup.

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
history and task records, and records the outcome of the background tools and
child tasks it cancels in the closed agent's history and transcript.

Each wait reports one kind of error. Execution errors belong to `Wait` and task
results. A failure while cleaning up a closed agent belongs to `Close` and
`WaitClosed`; `WaitIdle` and `Wait` never report it. A failure while cleaning
up a deleted agent is returned by `Delete`, and also by `WaitIdle`, `Wait`,
`WaitClosed`, and `Close`. The rule is the same for the root and for a child.
A cleanup failure is reported once by the agent that failed, by each ancestor
whose shutdown includes it, and by the session. Repeated waits return the same
error; the one exception is a child whose own or whose descendant's deletion
fails after its `Done` closed, which adds that failure to its `WaitClosed`.

## Explicit deletion

`agent.Delete(ctx)` permanently deletes the agent and its descendants. Admission
closes for the whole subtree before cancellation. Deletion cancels and joins tasks,
tools, callbacks, context editors, inbox watchers, and initializing children. It
unregisters inboxes, removes agent-owned transcript files, releases runtime state,
and removes agents from the session roster and lookup. Workspace files remain.

The context limits waiting only. Once deletion is accepted, it continues after a
wait timeout; call `Delete` again to join the same cleanup. Deleted-agent operations reject further work with `sdk.ErrAgentDeleted`;
on a deleted child of an open session this includes `Spawn`, `PrepareChildren`,
`Fork`, `Observe`, and `RegisterSystemNotice`. While the session is open,
`Close` and `Delete` may overlap on one agent: both complete and the agent ends
deleted. Once the session has closed, `Delete` returns `ErrSessionClosed` and
the agent stays closed with its state retained.
After the session closes, by root deletion or in any other way, session-scoped
admission reports `ErrSessionClosed` even on a deleted agent: `EditContext`,
`Spawn`, `PrepareChildren`, `Fork`, `Observe`, `RegisterSystemNotice`, `NewID`,
and `SetWorkLimits`. Identity and deletion status remain
inspectable, while runtime inspection is empty. Previously issued task and tool
handles retain their terminal results. `Session.Tasks()` returns retained task
handles independently of the current agent roster.

Do not synchronously wait for deletion from a callback or tool belonging to the
subtree being deleted: cleanup must join that execution. Deleting the root also requests session shutdown. New session admission fails
with `ErrSessionClosed`; use `Session.WaitClosed` to join deletion and session cleanup.
Deleting a child alone leaves the session alive.

## Automatic deletion

Set `agentctx.AgentParameters.DeleteOnTaskEnd` to `true` for disposable agents.
The setting applies equally to the root and child agents. A disposable root
ends its session when its task ends; a retained root keeps the session alive.
The zero value is `false`. The setting supports runtime parameter updates and
configuration callbacks. The last successfully resolved configuration for a task
controls deletion; its baseline supplies the initial value. Deletion applies after
success, failure, and cancellation, and also deletes descendants still running.

In `.zenloop/config.yaml` or an agent Markdown file's YAML frontmatter:

```yaml
delete_on_task_end: true
```

Agent files inherit the root configuration baseline. An explicit
`delete_on_task_end: false` overrides an inherited `true`. Reloads use the usual
configuration precedence. A surviving parent receives its child's terminal
result once even when the child deletes itself. Deleted parents receive no new
completion messages.

`Task.Wait` waits for the task result, not automatic deletion cleanup.
`Session.WaitIdle` also waits for that cleanup. Cleanup errors are returned by
`Delete`, `Session.WaitIdle`, `Session.WaitClosed`, and `Session.Close`, including errors from automatic
deletion; see [Closing a subtree](#closing-a-subtree) for which wait reports
which error. A successful task result remains successful independently of cleanup.
No expiration timers, restart
recovery, or persistent CLI mode are introduced.

## Observe progress

Set `OPENAI_API_KEY` and run from the repository root. The example watches session events while a task is active and waits separately for its result.

```sh
go run ./sdk/examples/progress
```

[Example source](../../../../../sdk/examples/progress/main.go).
