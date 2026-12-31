---
slug: sdk/configuration
api: sdk
aliases:
  - runtime-configuration
---

# Runtime configuration

Catalogs retain available implementations; capabilities select what is enabled. Session policy is a ceiling and agent policy can narrow it. Denial wins; an omitted allow list adds no restriction while an explicitly empty list permits nothing. Explicitly enabling a forbidden capability fails. Capability policy does not provide filesystem or process isolation. Update runtime objects rather than mutating source definitions.

## Update APIs

| API | Behavior |
| --- | --- |
| `Session.Update` | Submits configuration changes and returns an operation handle. |
| `Session.Reload` | Rebinds configured capabilities through the active reload callback. |
| `Session.Submit` | Admits input and updates in a single operation. |
| `AgentCallbacks.Configure` | Applies per-turn overrides without changing the baseline. |

A **turn** consists of one LLM call, its response, and the complete tool batch
requested by that response, if any. A **task** is a series of turns until the agent
declares completion, its queues are empty, and its completion hook allows it. Failure or cancellation can terminate a task earlier.

`Session.Start` returns an admission error. `Session.Wait` waits for the target
conversation and its subtree to settle and returns its latest result. The wait
context limits only that caller. Task records remain available for inspecting or
canceling a specific assignment. Each conversation allows one active task; use
`Session.Submit` to send input while busy. Queued work consumed at completion
boundaries is included before the conversation settles, even without a hook.

## Operation admission and consumption

Each agent has one bounded operation mailbox, with urgent and normal lanes.
FIFO is preserved within each lane. Urgent input may overtake normal operations.

| Payload | Urgency | Eligible boundary |
| --- | --- | --- |
| Message | Supplied; defaults to urgent | Between turns if urgent; at a completion attempt if normal |
| Configuration patch, including model and catalogs | Supplied; defaults to urgent | Between turns if urgent; at a completion attempt if normal |
| Background tool/agent completion | Always normal | At a completion attempt |

All accepted operations request processing. Configuration-only operations on an idle
agent apply without creating a task or invoking a model. User input and background
results may independently start tasks. An active task consumes urgent
messages and configuration updates before its next model call, after recording its complete foreground tool
batch. A successful tool-free response opens a boundary for all lanes and broker
input. Applied work continues the same task without invoking the end hook. Bounded
backlogs span subsequent completion attempts; invalid-only batches are rejected
without inference before checking for more work. An update with `NotifyOnError`
records the rejection as typed runtime feedback and continues the task to report it. There is no polling or timer-based retry.

For agents with an [output schema](../02-models/03-structured-results.md), a valid `submit_result`
call also opens this completion boundary after its tool acknowledgement. It must
pass the same queue and completion-hook checks before becoming the final answer.
Tool-free text still processes queued operations, but cannot finish a structured
task.

```go
text := "Please inspect the new failure."
op, err := session.Submit(ctx, sdk.Operation{Input: &sdk.UserMessage{Text: text}})
if err != nil { return err } // Admission failed; no operation was queued.
_, err = op.Wait(ctx) // Application completed; model work may still be running.
if err != nil { return err }
result, err := session.Wait(ctx)
_ = result
```

`Operation` requires exactly one of `Message`, `Update`, or `Completion`. Caller
inputs are snapshotted before admission returns. Model/tool implementations and
callback captures remain shared under their concurrency contracts. `OperationHandle`
resolves application independently of task success; canceling its wait does not
retract admitted work. Callbacks may enqueue work but must not wait for it.

`SessionConfig.QueueLimits` bounds pending operation count, text bytes, and batch
count. Defaults are 256 pending operations, 4 MiB pending content, and 32 operations
per boundary. Content bytes include message and completion text/identity;
configuration graphs are bounded by operation count and existing validation, not
by a claim of exact heap accounting. Overflow returns `messaging.ErrFull` without
admission. Queue limits and broker binding are fixed at construction.

## Baseline configuration and turn overrides

`Session.Update` queues an urgent `AgentUpdate` and returns an operation handle. Changes
apply before the next `Configure` callback at an eligible boundary. Effective
catalog changes add typed runtime entries. Each entry identifies the affected
resource, revision, and whether it is available or removed. `Configure` can
also cause entries when its effective catalog changes between turns.

```go
limit := 8
op, err := session.Update(ctx, sdk.AgentUpdate{
    Parameters: sdk.AgentParametersUpdate{MaxConcurrentTools: &limit},
})
if err != nil { return err }
task, err := op.Wait(ctx)
_ = task
```

Nil patch pointers preserve fields. Supplied lists replace selections, including
empty lists; explicit zero execution parameters select constructor defaults.
Disjoint patches merge against the baseline in application order. Invalid patches
publish nothing, fail their handles, and do not prevent later valid operations.
An invalid-only batch performs no inference. Transcript/history failures fail the
task and resolve every affected handle.

Skill catalog changes update available metadata; instruction bodies still load
through `load_skill`. Subagent catalog changes update recipes for future children;
existing children retain their configuration. Catalog changes never launch work.

`AgentCallbacks.Configure` remains a per-turn override using the same patch type.
It does not mutate the baseline. Task/delivery callback changes and replacement of
`Configure` itself require `Session.Update`; returning them as a turn patch is an error.
Queue consumption precedes `Configure`, context
preparation, prompt composition, and request freezing. One effective configuration
supplies the entire model call and its resulting tool batch. Context editing stays
inside exclusive idle editing and `PrepareContext` scopes, outside the mailbox.

The optional `code/yaml` reload adapter parses harness files and queues a root update, returning
an operation handle. Go callbacks survive reload. Supply the same Go overrides and
compiled helpers on reload. Filesystem, transcript, identity, queue limits, and
broker resources are not replaced by a configuration patch.

## Task completion gate

`AgentCallbacks.ReviewTaskResult` runs after a valid text completion or structured
submission is retained and queue processing finds no work. An absent callback or a zero `TaskReviewDecision` allows completion.
`Continue: true` requests another turn, including when `Feedback` is empty. Errors fail the task and preserve their identity. Failures, cancellation,
refusals, output limits, and invalid responses bypass the gate.

```go
root.Callbacks.ReviewTaskResult = func(ctx sdk.TaskReviewContext) (sdk.TaskReviewDecision, error) {
    if moreWorkNeeded(ctx.Messages) {
        text := "Check the remaining requirements before finishing."
        return sdk.TaskReviewDecision{Continue: true, Feedback: text}, nil
    }
    return sdk.TaskReviewDecision{}, nil
}
```

`TaskReviewContext` supplies independent agent, history, and candidate-result snapshots
with the task context and ID. Opaque provider replay stays immutable and shared.
Callbacks execute without state locks and may submit work but must not wait on it.
Queues are checked again afterward: work arriving during the callback continues
this task. Input arriving after the final empty check is scheduled subsequently.

Feedback is a typed runtime entry scoped to the next response in the same task.
An empty `Feedback` produces an explicit continuation instruction. Compaction
keeps the instruction when that response is still pending. If a different task
starts after an interruption, the SDK records that the continuation has expired.
All normal turn callbacks still run.

Continuations retain the same task identity, cancellation context, accumulated
statistics, and model-call budget. Updated limits take effect normally; the budget
is never reset by continuation. Candidate assistant responses remain in history,
but only accepted completion supplies `SessionResult.Text` and, for structured
agents, `SessionResult.Output`. `TaskEnd` is the final
observation event, emitted once on actual completion, failure, or cancellation;
work submitted from that observer belongs to a subsequent task.

## Broker and background integration

Set `SessionConfig.Messaging` to a host-owned broker to register the root inbox.
`Agent.Inbox` exposes its routing identity. Coalesced non-consuming notifications
wake the scheduler; actual consumption happens at an eligible boundary. Sender,
message identity, destination, and body enter retained history before consumption
is acknowledged. Failed insertion retains broker messages. Closing the session
unregisters its inbox while leaving the shared broker open. `SchedulingFailed`
events expose readiness errors. Independent sources have no total ordering across
one another; each source and urgency lane preserves its ordering.

`SessionConfig.WorkQueue` adds construction-time idle wake controls and separate
body/rendered/count limits. Per-agent `AgentCallbacks` customize whole-batch
policy, formatting and wake decisions. `Agent.DeliverPending`
commits one idle batch without inference; selected messaging tools bind to the
executing agent. See [delivery and tool contracts](10-message-delivery.md#sdk-delivery-and-configuration).

Host producers can submit `BackgroundCompletion{Kind, ID, Text}` through the
normal operation lane. They retain their result if admission fails, and that lane
waits for a completion attempt while a task is active. This operation API does not own the underlying work.

SDK-managed background tools and child tasks use a dedicated retained completion
path. Their launch call returns a handle in its original tool-response batch; the
eventual result is delivered once at a safe history boundary. Active agents see
it before a later model request, while idle agents automatically continue. The
request-only active-work reminder is independently refreshed and never persisted.
`background.BackgroundTools()` bundles the optional wait/list/cancel controls.

Cancellation and shutdown are immediate controls. Shutdown resolves pending local
handles and joins owned tasks, scheduling, and editing before closing resources.
Failed agents do not restart automatically. Explicit task cancellation suppresses
automatic continuation until a new explicit start validates the history. Messages still in the broker
remain inspectable until registration teardown. No restart recovery is provided.

Model adapters preserve immutable source history and project it for the destination
model when replay is incompatible. Prompt/tool changes can still violate native
provider signature restrictions; provider errors propagate rather than silently
removing proof. Generation and counting use the same destination projection.

## Choosing configuration update urgency

`Session.Update(ctx, patch)` defaults to urgent delivery between complete turns. Use `Session.Submit` to select
an explicit priority for any configuration patch:

```go
patch := sdk.AgentUpdate{
    Parameters: sdk.AgentParametersUpdate{Model: &nextModel},
}
op, err := agent.Submit(ctx, sdk.Operation{
    Update: &patch,
    Urgency: messaging.Urgent,
})
```

An urgent update never interrupts the current model request or foreground tool
batch. All calls in that batch use captured configuration and their results enter
history before the update becomes eligible. FIFO holds within each priority;
urgent operations can overtake normal ones. A later-applied replacement controls
fields touched by both patches. The current turn's callbacks also remain captured.
Already-running background work retains its captured configuration.

A configuration-only update applies without inference on an idle agent at either priority.
Its successful operation handle returns a nil consuming task. Normal
updates apply at a completion attempt, continue the same task, and require a fresh
answer or structured submission before the task finishes. `OperationHandle.Wait`
reports application, not inference completion; its wait context does not retract
admitted work. The optional `code/yaml` reload adapter uses the same configuration APIs.

Catalog updates emit one-request reminders describing the committed changes.
They do not enter history or the archived transcript. `NotifyOnError: true` on an
update requests a transient `<configuration-update-error>` notice if application
fails; the handle still returns the validation error and the old configuration
remains active. It cannot be used with message or completion operations.
See [catalog refresh](../../../code/03-reference/02-project/02-configuration-reloads.md) for the agent-facing tool.

## Update a running session

Set `OPENAI_API_KEY` and run from the repository root. The example waits for an idle session's update to apply before starting a task.

```sh
go run ./sdk/examples/update
```

[Example source](../../../../../sdk/examples/update/main.go).
