# ZenLoop Code workspace

## Native ZenLoop Code workspace

Build a macOS-first workspace using the existing authenticated loopback HTTP/SSE
backend and `code/client`. Keep desktop dependencies out of SDK and CLI builds.

- Provide project navigation, saved conversations, root and child agent
  conversations, queue controls, tool activity, cancellation, and settings.
- Render Markdown and expandable tool results. Surface interrupted work, startup
  and configuration failures, and restoration errors in the workspace.
- Supervise one backend worker per open project. Stop workers on quit and restore
  conversations on reopening without restarting interrupted work.
- Package the compatible backend executable with the app. Retire the bundled
  browser app after the desktop workspace ships and retain the HTTP/SSE contract.
- Exercise project opening, conversation switching, sending, cancellation,
  restart, and backend failure with deterministic test fixtures.

### Backend follow-ups

- Decide whether interrupted workflows can continue from saved progress and what
  replay guarantees that would require. Today interrupted runs retain outcomes
  and require a new submission to start work.
- Finish [pending-message editing and withdrawal](#editable-message-queues)
  for the workspace. Decide whether and where to add token streaming, which is
  deferred in the original desktop plan.
- Revisit graph-oriented orchestration and browser automation when a concrete
  use case calls for them.

The [original desktop plan](../.archive/zenloop-code-desktop-plan.md) and
[Phase 1 backend design](../.archive/zenloop-code-phase-1-plan.md) preserve the
earlier design.

## Editable message queues

The SDK and Code backend already expose queue snapshots, and the browser
workspace displays them. Add editing and withdrawal to the existing queue.
See the [original browser plan](../.archive/web-ui-plan/README.md).

### Outcome and public API

Make pending user messages editable and withdrawable for every agent. Reuse
the existing operation IDs, queue, and scheduling boundaries.

```go
func (s *Session) EditQueuedMessage(ctx context.Context, id OperationID, text string) error
func (s *Session) WithdrawQueuedMessage(ctx context.Context, id OperationID) error

// New sentinel errors:
// ErrMessageNotQueued: absent, already claimed, or not a user-message operation.
// ErrOperationWithdrawn: outcome returned by a withdrawn operation's Wait.
```

Keep `QueuedMessages` scoped to local pending user inputs. Mutations use their
operation IDs and preserve the existing delivery order.

### Admission, mutation, and races

- Editing replaces only text; ID, urgency, and ordering remain unchanged. Follow
  existing message-content rules rather than adding new restrictions on empty text.
- Recalculate byte accounting using the replacement text. An over-limit edit
  returns the existing queue-capacity error and leaves the original intact.
- Withdrawal removes exactly one pending entry, releases its bytes and pending
  slot, and resolves its original handle with `ErrOperationWithdrawn` and no task.
  Clear removed slice references so message payloads are not retained accidentally.
- The atomic cutoff is removal by `takeOperations`, rather than completion of
  history insertion. Once claimed, edits and withdrawals fail with
  `ErrMessageNotQueued`, even while `OperationHandle.Done` remains open.
- Look up and mutate under the existing session-then-agent lock order, coordinating
  with dequeue, deletion, shutdown, and queue admission. Do not invoke callbacks
  or perform I/O while holding these locks.
- Validate the caller context before committing. Cancellation after a successful
  mutation does not undo it. Deleted and closed runtimes return existing lifecycle
  errors. Repeated withdrawal returns `ErrMessageNotQueued`.
- Concurrent edits are serialized; the last successful edit wins. No revisions,
  undo records, or retained withdrawn-message collection are introduced.
- Notify existing scheduler and idle waiters where necessary. Emit a committed
  invalidation for session observers after a successful mutation.

### Backend and workspace

Expose edit and withdrawal through the authenticated Code API and Go client.
Use the existing session and agent scope and return a clear conflict when
execution has claimed the message. Publish changes through the current SSE
invalidation mechanism. In the workspace, preserve the user's draft when an
edit fails and refresh the queue after a claim conflict.

### SDK example

This fragment assumes an active agent, so the message remains pending until an
eligible boundary. An idle agent can claim a submitted message immediately.

```go
text := "Review the agent lifecycle."
op, err := agent.Submit(ctx, sdk.Operation{Input: &sdk.UserMessage{Text: text}})
if err != nil {
    return err
}

err = agent.EditQueuedMessage(ctx, op.ID(), "Focus on cancellation behavior.")
if errors.Is(err, sdk.ErrMessageNotQueued) {
    // The agent already claimed it; show that outcome to the user.
    return nil
}
return err
```

The alternative action is `agent.WithdrawQueuedMessage(ctx, op.ID())`.
Editing does not resolve the handle. A successful `op.Wait(ctx)` still means
the operation was applied, independently of the eventual model result.

### Concrete tests and acceptance

Use a gated fake model to keep a real agent busy while inspecting its queue.
Release the gate only after the mutation being tested has completed.

- Submit A then B, edit A, and assert the next model request contains the edited
  A followed by B, with neither original A nor duplicates; IDs remain stable.
- Mix normal and urgent entries and assert snapshot and delivery ordering agree.
- Withdraw A, assert its handle returns `ErrOperationWithdrawn`, and verify A never
  reaches history or the model while B still does.
- Exercise exact byte-limit growth, overflow with original preserved, shrinking,
  and freed count/byte capacity after withdrawal, including multibyte UTF-8 text.
- Gate history insertion after claim: the handle is unresolved but mutations
  already fail. Competing mutation/claim operations must produce either a
  successful mutation reflected in execution or `ErrMessageNotQueued`.
- Snapshots cannot mutate retained state. Non-message and unknown IDs cannot
  affect unrelated operations. Shutdown/deletion resolve remaining handles once.

Run the focused SDK tests with `-race`, then existing operation, lifecycle, and
queue-boundary tests. Exercise the API conflict and client invalidation against a
gated task. Cover the workspace edit and withdrawal controls with a scripted API.
