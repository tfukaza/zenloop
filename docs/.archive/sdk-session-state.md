# SDK session state and ownership

Implemented. See the [SDK reading map](../../sdk/README.md) for the current layout.

Make it possible to read `Session` and see where an agent keeps its current
work, conversation, and lifecycle state. One `Session` owns one agent and one
conversation. The public API starts, waits for, and stops work on that session.
A private `task` marks one stretch of the model and tool loop. The shared
runtime owns the agent tree and scheduler.
This follows the [implemented lifecycle cleanup](sdk-session.md).
The live fields already use `instruction` and `inFlightWork`.

## 1. Keep task execution private to the session

Implemented. The SDK keeps one current task on each session. Callers use
`Start`, `Wait`, and `Stop`. `Cancel` begins shutdown. The CLI, server, workflows,
and model-facing subagent tools address agents by ID. Applications can collect
results as they happen through `RegisterCallbacks` with `AfterTask`. Checkpoints retain agent
lifecycle and run status. Saved answers are part of conversation history.

When a child produces a final answer, the SDK records it in the parent's
conversation with the child's agent ID. The child can stay idle for follow-up
work. `RunEnd` can close the session or delete it after recording. A run without
a final answer has no report to send.

## 2. Derive agent activity from the task's state

Implemented.

### 2.1. Separate lifecycle from task execution

The private task's status is the source of truth for execution. A live task
starts in `Running` and ends as `Completed`, `Failed`, or `Canceled`. On restore,
a task that was running becomes `Interrupted`. Store the outcome with the terminal
status and then signal task completion. The ended task stays in `currentTask`
until the next successful admission or agent deletion. [Task state](../../sdk/task.go) ·
[Task statuses](../../sdk/work/work.go)

Keep the agent's lifecycle phase in `agentState` under the agent mutex. It
controls admission, stop, close, and deletion. Use one internal `Open` phase
once the agent has admitted its first task and its lifecycle permits more work.
Derive the public `Running` and `Idle` statuses from `Open` and `currentTask`.
When the lifecycle has a pending stop, failure, close, or deletion, report
that lifecycle status. Use the current task's identity internally when
coordinating completion or recovery.
[Current lifecycle phase](../../sdk/agent_phase.go) · [Snapshots](../../sdk/agent_tree.go)

| Agent phase | Current task | Public agent status |
| --- | --- | --- |
| `Unassigned` | Empty | `Unassigned` |
| `Open` | Running | `Running` |
| `Open` | Ended | `Idle` |
| `Stopping` | Running while cancellation takes effect | `Stopping` |
| `Retiring` | Ended, with a final answer queued for the parent | Ended status, usually `Idle` |
| `Closing` | Running or ended while cleanup continues | `Closing` |

Replace the `retiring` boolean with the internal `Retiring` phase. Enter it when
a child has finished and its configured automatic close or deletion is waiting
for the parent's conversation to record the final answer. Reject new work in
this phase. Once the answer is recorded, start the configured shutdown. If
recording fails, keep the child available for inspection and explicit cleanup.
The task finishes and the parent can continue its own run during this handoff.
[Child completion](../../sdk/admission.go) · [Recording the answer](../../sdk/background.go)

Keep transient phases and slot reservations out of checkpoints. Project the
recoverable lifecycle and run status from the admission or completion being
committed. Restore an interrupted task into `currentTask` with a terminal status
and a free work slot.
[Checkpoint projection](../../sdk/checkpoint_runtime.go) · [Restore](../../sdk/checkpoint_runtime.go)

### 2.2. Use one enum for temporary reservations

Each agent stores one `reservation` enum field, of type `workSlotKind`, under
its mutex. It holds one of the first four values below. The SDK computes the
effective work slot by returning `workSlotTask` while `currentTask` is running
and returning `reservation` otherwise.

| Enum value | How it is determined | Meaning |
| --- | --- | --- |
| `workSlotFree` | Stored in `reservation` | Available for an operation allowed by the lifecycle phase. |
| `workSlotPreparing` | Stored in `reservation` | Admission or preparation has reserved the agent. |
| `workSlotDelivering` | Stored in `reservation` | Scheduled or explicit delivery and the associated idle updates. |
| `workSlotEditing` | Stored in `reservation` | A context edit is in progress. |
| `workSlotTask` | Derived from `currentTask` | The task is running, including while it waits for child tasks. |

Replace `scheduling` and `editing` with `reservation`. Admission publishes the
running task in `currentTask` and releases its reservation after the checkpoint
succeeds. A failed admission releases its reservation and leaves the previous
task in place. `Stop` on an open agent changes the phase to `Stopping` while
the task still owns the conversation. Close and deletion fence new work
immediately and keep their lifecycle phase when the task ends. Where both
locks are required, take the runtime lock first.
[Admission](../../sdk/admission.go) · [Cleanup](../../sdk/lifecycle.go)

### 2.3. Limit existing subagents and remove `continuation`

- Replace `MaxRunningSubagents` with `MaxSubagents` (`max_subagents` in YAML and
  the API, `--max-subagents` in the CLI). Count every non-root session still in
  the runtime's tree, including prepared, idle, hibernated, retiring, and
  closed children. A fork counts as a child. Only removing a child from the
  tree frees its place. Restored children count toward the same limit.
- Enforce the limit on child creation. Reserve space for children being
  initialized under the runtime lock so concurrent requests share the same
  limit. Reject a batch that does not fit before creating any children, and
  release its reservation after cleaning up a failed initialization. Remove
  `runningSubagents` and the subagent-capacity checks from task admission and
  the scheduler. An existing agent can start a run whenever its own lifecycle
  and work slot permit it.
- Remove `continuation` without adding `needsModelReply`. For an idle delivery
  that saves input and should prompt a model response, use the same reservation
  from delivery through admission of the follow-up task. Pass the delivery
  outcome directly into that run so it can call the model with the input already
  in history. If a configuration update arrives during the handoff, apply it
  at the next run boundary before the model call. A delivery that is deferred,
  records a result without waking the agent, or only updates configuration can
  release the reservation without starting a task. Shutdown or admission
  failure ends the handoff through the normal lifecycle and error paths.
  [Scheduler](../../sdk/scheduler.go) · [Run boundary](../../sdk/turn.go)

### 2.4. Make child-first ordering explicit

- `Session.Start` starts the addressed session. Remove recursive starts, the
  automatic wait for active children, the `barrier` field, and its startup wait
  tracing. A parent can run concurrently with its children. The model can use
  `spawn_agent` to launch a child and call `wait_agent` at the point where it
  needs the child to finish.
- Move child-first ordering into the caller. Update the deterministic team
  workflow, CLI, and examples that rely on recursive startup to prepare their
  selected children with `PrepareChildren`, start them explicitly, and wait for
  those runs before starting the lead. The lead records any queued answers
  through normal context delivery before its first model call. If launching
  the batch fails partway through, the caller cancels and settles the members
  it started.
- Make recording a child answer without waking an idle parent available to the
  host-orchestrated sequence through `SpawnRequest.RecordOnly`. This lets a
  reused lead collect reports and wait for the caller's explicit `Start`.
  Deliver each answer through the normal
  parent conversation path, including the `Retiring` handoff. Ordinary
  asynchronous children keep their usual delivery behavior. Report ordering
  follows delivery order. Any dependency on review order belongs to the caller.
  [Child creation](../../sdk/subagents.go) · [Workflow runner](../../sdk/workflow/runner.go) ·
  [CLI team startup](../../code/cmd/zlc/main.go) · [Team example](../../sdk/examples/retained-team/main.go)

## 3. Group the remaining session fields by owner

Implemented.

### 3.1. Lifetime and shutdown

Construct each `agentLifetime` in `newNode` from a parent context. The root
derives from the runtime context. A new, forked, or restored child derives from
its parent's context. Store the derived context and its matching cancel
function together. When tracing adds values to that context, keep its
cancellation chain. The lifetime and its wait group stay in place for the life
of the session.

`Session.Cancel()` still starts subtree shutdown. The lifecycle phase fences
admission before cancellation and waiting. Operations register with the wait
group at their existing admission boundary, including child creation, inbox
watchers, edits, background tools, and hibernation reads. The teardown owner
joins those operations, releases the agent's resources, and closes the agent's
completion channel once. A delete that arrives during close joins that same
completion before removing the agent. The runtime keeps its own wait group and
completion channel for shared resources and the root's `Done()`.
[Construction](../../sdk/session.go) · [Inbox watcher](../../sdk/delivery.go) ·
[Shutdown](../../sdk/lifecycle.go)

### 3.2. Per-agent telemetry

Give each agent an `agentTelemetry` value that owns its lifetime span and three
counters. Count finished tasks and sum `SessionResult.ModelCalls` and
`SessionResult.ToolCalls`. Count a task once at terminal publication, including
failures and cancellations. The totals follow the run's existing accounting
and exclude child runs and independent background tool executions. Those keep
their own spans and events. The shared tracing provider remains the exporter.

```go
type agentLifetime struct {
    ctx      context.Context
    cancel   context.CancelFunc
    inFlight sync.WaitGroup
    done     chan struct{}
}

type agentTelemetry struct {
    span           *tracing.Span
    tasksFinished  int
    modelCalls     int
    taskToolCalls  int
}
```

Update the counters under the agent lock before `task.finish` makes the work
slot available. End the lifetime span after joining owned work, with
`tasks_finished`, `model_calls`, and `task_tool_calls` as terminal measurements.
Keep the existing span outcome and exactly one end on close, direct deletion,
close followed by deletion, and failed initialization after the span starts.
Call the exporter outside the agent and runtime locks. Preserve trace identity
on new, restored, and forked sessions. Every new instance starts its own
totals at zero. Keep telemetry optional and in memory for that instance.
[Task completion](../../sdk/admission.go) · [Resource release](../../sdk/lifecycle.go) ·
[Tracing API](../../sdk/tracing/span.go)

### 3.3. Put the other mutable fields with their owners

Use named value fields on `Session` so field access shows ownership. Keep the
existing `Session` mutex and runtime mutex. These groups organize fields with
the same responsibility while keeping their current synchronization and
publication rules.

| Group | Fields it owns today |
| --- | --- |
| `agentState` | Lifecycle phase, work reservation and current task, as implemented in Section 2. |
| `agentDefinitionState` | `preparedDefinition`, `turnBase`, `turnPrepared`, `loadedTools`, `toolExposureVersions`, `toolSessionBindings`, and `pendingLoads`. Replace the embedded definition with an explicit baseline field and keep each turn's prepared view distinct from that baseline. |
| `agentConversation` | `history`, `transcript`, `observation`, `idleSince`, `sleeping`, `waking`, and `residencyErr`. Keep the order of mutation, checkpoint, and transcript operations. Hibernation still unloads the retained conversation and rebuilds it on wake. |
| `agentDelivery` | `pending`, `pendingBytes`, `completions`, `inbox`, `inboxVersion`, `inboxChecked`, `awaitAssignment`, and `unrecordable`. The assignment gate still controls inbox wakeup after fork or restore. |
| `agentRuntimeContext` | `runtimeCatalog`, `runtimeChannels`, the channel version and listing flag, the catalog revision and seed flag, and `liveNotices`. Keep live notices scoped to their existing lifetime. |
| `agentCleanup` | `cleanupErrors` and `deletion`, both still owned by the agent under the runtime mutex. |

Keep the identity and creation options directly visible on `Session`. Keep
`fileView` as the workspace cache and `sessionCallbacks` as the registered
hooks. `invoked` continues to hold this session's background tool handles under
the runtime mutex. Update the field comments where the owning lock differs
from the default. When both locks are needed, acquire the runtime lock first.

The resulting `Session` should read roughly like this.

```go
type Session struct {
    runtime     *sessionRuntime
    id          string
    parentID    string
    instruction string
    forkKind    ForkKind
    recordOnly  bool

    lifetime     agentLifetime
    telemetry    agentTelemetry
    fileView     workspaceview.Cache

    mu               sync.Mutex
    state            agentState
    definition       agentDefinitionState
    conversation     agentConversation
    delivery         agentDelivery
    runtimeContext   agentRuntimeContext
    sessionCallbacks []*SessionCallbacks

    invoked []*ToolRun  // guarded by runtime.mu
    cleanup agentCleanup // guarded by runtime.mu
}
```

## 4. Store the fork kind as one enum

Implemented.

Use a string-backed `ForkKind` in the SDK and a single required `fork_kind`
field on every persisted agent definition. The enum records where the fork's
definition comes from. A fork remains a child in the live tree.

| Go constant | Serialized value | Meaning |
| --- | --- | --- |
| `ForkNone` | `none` | The original root or an ordinary child. |
| `ForkFromRootDefinition` | `root_definition` | A fork using the root definition. |
| `ForkFromChildDefinition` | `child_definition` | A fork using a named child definition. |

```go
type ForkKind string

const (
    ForkNone                ForkKind = "none"
    ForkFromRootDefinition  ForkKind = "root_definition"
    ForkFromChildDefinition ForkKind = "child_definition"
)

type AgentCheckpoint struct {
    // Other checkpoint fields omitted.
    ForkKind ForkKind `json:"fork_kind"`
}
```

- Initialize ordinary nodes to `ForkNone`. A fork of the root or of a
  root-derived fork gets `ForkFromRootDefinition`. A fork of an ordinary child
  or of a child-derived fork gets `ForkFromChildDefinition`. Put the kind in
  `forkSnapshot` and use it in both host and model-tool fork creation. Keep
  the kind on the session for its whole lifetime. Explicit startup and the
  inbox wakeup gate retain the behavior implemented in Section 2.
  [Fork creation](../../sdk/subagents.go) · [Start rules](../../sdk/admission.go)
- Replace `Forked` and `ForkRootBinding` in Go and the two boolean keys in
  persisted state. Require `fork_kind` even for ordinary nodes. Share validation
  through the checkpoint contract so SDK restore, Code journal replay
  (including metadata-only reads), and recipe inspection reject missing or
  unknown values and fork variants on the root. Validate before invoking a
  host resolver or publishing an agent. For SDK restore without a host recipe,
  either fork variant inherits its parent's prepared definition. For Code's
  recipe, resolve `root_definition` against the recipe root and
  `child_definition` against the named declaration. Ordinary children resolve
  by name. Update the checkpoint fixtures and public reference with the new
  required field. [SDK checkpoint](../../sdk/checkpoint.go) ·
  [Code journal](../../code/internal/sessionstate/state.go) · [Code YAML recipes](../../code/yaml/recipe.go)

## Implementation order and verification

1. Group lifetime and telemetry first. Verify cancellation propagation, root
   versus child `Done()`, joining registered work, and close racing with
   deletion. Use the tracing fixture to check per-agent counters over multiple
   runs, failed and canceled runs, zero counters after restore, span parentage,
   and one terminal span after cleanup.
2. Group the remaining fields with their current owners. Exercise the existing
   context edit and durability, definition update, tool replay, delivery,
   hibernation, and subtree cleanup tests under the race detector.
3. Cut over the fork schema in the SDK and Code together. Cover ordinary roots
   and children, forks of each, and forks of forks through live creation and
   checkpoint restore. Check recipe inspection and reject missing or invalid
   kinds, including a fork variant on the root.
4. Start the [SDK directory reorganization](sdk-directory-organization.md)
   from the settled field layout. Run `go test -race ./... ./sdk/...` and
   `go vet ./... ./sdk/...` before moving files so the structural changes have a
   verified baseline.
  [Admission cases](../../sdk/admission_states_test.go) ·
  [Prepared tree tests](../../sdk/internal/integration/lifecycle/prepared_tree_test.go) · [Restore tests](../../sdk/checkpoint_test.go)
- Check per-agent telemetry totals over several tasks, including canceled and
  failed runs. Verify trace correlation and one lifetime-span completion when
  close and delete overlap, and exercise the tracing-disabled path.
  [Runtime tracing tests](../../sdk/internal/integration/observability/tracing_runtime_test.go) ·
  [Cleanup tests](../../sdk/lifecycle_cleanup_test.go)
- Round-trip all fork kinds. Cover a fork of a root fork, a fork of a child
  fork, both SDK and YAML restore paths, settings inspection, and invalid
  checkpoint values. Apply the [repository cutover rule](../../AGENTS.md) to
  callers, tests, examples, and affected references.
- Run `go test -race ./... ./sdk/...` and `go vet ./... ./sdk/...`.
