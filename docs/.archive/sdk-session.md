# SDK session cleanup

Implemented. See the [SDK lifecycle reference](../public/adk/03-reference/03-runtime/02-session-lifecycle.md) for current behavior.

## Agent lifecycle and runtime ownership

Rename the `Session.session` field to `runtime`. A `Session` owns one agent.
Its `runtime` points to the shared `sessionRuntime` that owns the agent tree,
scheduler, and workspace.

[Admission](../../sdk/admission.go), [snapshots](../../sdk/agent_snapshot.go),
and [teardown](../../sdk/lifecycle.go) use the same agent phase. Transition
logic takes the agent lock, preceded by the runtime lock when touching the
shared runtime or agent tree.

### State machine

```mermaid
stateDiagram-v2
    [*] --> Live

    state "Live agent" as Live {
        [*] --> Unassigned
        Unassigned --> Running: first assignment admitted
        Idle --> Running: next assignment admitted
        Running --> Idle: task succeeds

        Running --> Stopping: Task.Cancel()
        Stopping --> Stopped: task exits
        Running --> Stopped: task context canceled
        Stopped --> Running: explicit Start succeeds

        Unassigned --> Failed: fatal agent error
        Idle --> Failed: fatal agent error
        Running --> Failed: fatal agent error
        Stopping --> Failed: fatal agent error
        Stopped --> Failed: fatal agent error
    }

    Live --> Closing: close or runtime shutdown
    Live --> Deleting: delete
    Closing --> Closed: cleanup completes
    Closing --> ClosingWithDeletePending: delete arrives during close
    ClosingWithDeletePending --> Removing: close cleanup completes
    Closed --> Removing: delete while runtime is open
    Deleting --> Deleted: cleanup and removal complete
    Removing --> Deleted: removal completes
```

- **First assignment.** `Unassigned` means the agent has never been assigned a
  task. The root can receive work immediately. Prepared children keep their
  first-assignment rules, including the exceptions for supervised assignments
  and forks. `Idle` is the state between successful assignments.
- **Task ownership.** `Running` is the normal execution state. `active` keeps
  the task handle while the agent owns it, including during a stop, close, or
  delete. Publish `Running` only after admission succeeds, including the
  checkpoint write when configured. A late task outcome must respect a close or
  delete that already owns teardown.
- **Stop and resume.** `Task.Cancel()` blocks new input immediately and the
  task keeps its reservation until it exits. Configuration updates remain
  available while stopped. Only an admitted explicit start resumes a stopped
  agent. A rejected start leaves it stopped. A fatal agent failure takes
  precedence over a task stop.
- **Closing.** Entering `Closing` immediately fences new work. Keep tracking
  work already admitted until it exits, then release resources and enter
  `Closed`. [Current shutdown](../../sdk/lifecycle.go) requests cancellation
  of ongoing work and waits for it to exit. Letting that work finish normally
  would be a separate graceful shutdown policy that can use the same phase.
- **Deletion.** Close keeps the conversation. Direct deletion owns both release
  and removal.
  `ClosingWithDeletePending` lets the close owner finish release before
  `Removing` discards the conversation. `Removing` also handles deletion of an
  already closed child. The transition assigns the release owner, so
  `released` can go away. Callers joining an in-progress deletion receive
  the outcome of that operation.
- **Completion signals.** Use the phase for admission and status checks. Keep
  close and delete channels to wake waiters when cleanup finishes. Remove the
  redundant `Session.closeDone` field. Have `Done()` return the agent's close
  channel for a child and the shared runtime's shutdown channel for the root.
  Have `WaitClosed()` wait on `Done()`. A child that closes first can signal
  close completion before removal finishes. Direct deletion completes both
  signals when it finishes.

### State and records

- The [agent phase](../../sdk/agent_phase.go) replaces `failed`, `suppressResume`,
  `released`, and the old teardown flags. Keep task handles, edit and scheduling reservations, context
  residency, and inbox wakeup policy as separate data because they can coexist
  with a lifecycle phase.
- Remove the mutable `started` field. Use the retained assignment records to
  answer whether an agent has ever been assigned work, including after close
  or deletion where the runtime still retains task results. Update restore
  and checkpoint validation together so they use consistent task records.
- Project snapshots from the lifecycle state and report `ActiveTaskID` while
  the task handle is present. Expose closed and closing states explicitly.
  Report deletion in progress as `Deleting` while waiting on an existing
  close or removing an already closed agent.
- Define the [checkpoint projection](../../sdk/checkpoint_commit.go) around
  what a new runtime can recover. A closed runtime can leave a recoverable
  conversation. A deleted conversation stays deleted. Restore interrupted
  assignments as retained outcomes without rerunning them. Update
  [SDK restore](../../sdk/checkpoint_restore.go) and
  [Code recovery](../../code/internal/sessionstate/state.go) in the same
  cutover. The deletion checkpoint removes the entire subtree in one record.
  A closing agent can commit metadata without overwriting its recoverable status.

### Cleanup error ownership

Record each cleanup failure once, against the agent that encountered it.
Build subtree reports by walking the live tree and joining the records in
scope. [`CleanupError`](../../sdk/lifecycle.go) replaces the error copies previously
stored on ancestors. Keep shared failures, such as closing the workspace, on the
runtime. Keep task outcomes on their task handles.

Before removing a child, finish cleanup, log any failures with the agent ID,
and queue a summary of the cleanup outcome for its parent if the parent can
still receive it. Use the existing delivery path so removal can finish even
if the parent reads the message later. The SDK already queues a
[child's task result](../../sdk/admission.go) before automatic deletion.
Cleanup failures from deletion are a separate outcome. When the parent is
also shutting down, report those failures through the teardown operation and
logs.

Discard the agent's error list when it is removed. Callers already joining
the deletion can receive its result, including errors from child deletions
that operation joined. Keep no runtime archive of deleted agents' errors.
Later subtree queries and waits, including `WaitIdle()` and `Session.Wait()`,
stop surfacing historical deletion failures. Use logs to investigate those
failures after deletion.

### Acceptance

- Extend the [admission and status matrix](../../sdk/admission_states_test.go)
  for first assignment, stop and restart, fatal failure, and shutdown while a
  task still owns the agent. Verify that `Closing` rejects new work while
  `Done()` stays open until work and cleanup finish. Verify the distinction
  between a busy task and a stopped agent when submitting work.
- Cover direct delete, close followed by delete, delete during close, and
  repeated callers. Verify exactly one resource release and the separate
  completion boundaries for children and the root.
- Verify that a cleanup failure is logged and queued for a parent that can
  receive it before removal. Check that callers joining the deletion can see
  its error, and that later tree queries and waits omit it. Unrelated branches
  stay unaffected.
- Exercise checkpoint failure during admission and task completion, then
  verify interrupted, stopped, and deleted agent behavior on restore.
- Apply the [repository cutover rule](../../AGENTS.md) to affected SDK and Code
  callers, tests, examples, and docs. Run the focused lifecycle and recovery
  tests with the race detector.
