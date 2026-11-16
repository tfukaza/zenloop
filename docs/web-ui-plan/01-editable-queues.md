# Phase 1: editable message queues

Status: planned. [Plan index](README.md).

## Outcome and public API

Make pending user messages inspectable, editable, and withdrawable for every
agent. Reuse the existing operation queue and scheduling boundaries; do not
introduce another message delivery system.

```go
type OperationID string

func (h *OperationHandle) ID() OperationID

type QueuedMessage struct {
    ID      OperationID
    Text    string
    Urgency messaging.Urgency
}

func (a *Agent) QueuedMessages() []QueuedMessage
func (a *Agent) EditQueuedMessage(ctx context.Context, id OperationID, text string) error
func (a *Agent) WithdrawQueuedMessage(ctx context.Context, id OperationID) error

// New sentinel errors:
// ErrMessageNotQueued: absent, already claimed, or not a user-message operation.
// ErrOperationWithdrawn: outcome returned by a withdrawn operation's Wait.
```

Assign an opaque operation ID when admitting any operation, including the internal
operation created by `Start`. IDs belong to admission handles and are distinct
from the IDs assigned to messages inserted into conversation history.

`QueuedMessages` returns independently owned snapshots in effective processing
order: urgent FIFO followed by normal FIFO. It includes only local pending
user-message operations, excluding configuration updates, completion notifications,
and broker messages. Deleted agents return an empty snapshot.

## Admission, mutation, and races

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
- Notify existing scheduler/idle waiters after mutation where necessary. Phase 2
  will additionally notify public session observers.

## SDK example

This fragment assumes an active agent, so the message remains pending until an
eligible boundary. An idle agent can claim a submitted message immediately.

```go
text := "Review the agent lifecycle."
op, err := agent.Submit(ctx, sdk.Operation{Message: &text})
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

## Concrete tests and acceptance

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
queue-boundary tests. This phase is complete without an HTTP server or UI.
