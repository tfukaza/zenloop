# Phase 2: session observation and background work control

Status: planned. Depends on phase 1. [Plan index](README.md).

## Outcome and public API

Let a host observe committed changes across every agent in a session, independently
of mutable agent callbacks. Keep notifications small and coalesced.

```go
type Subscription struct {
    Changed <-chan struct{}
    // Private subscription ownership and cleanup state.
}

func (s *Session) Observe(ctx context.Context) (*Subscription, error)
func (s *Subscription) Close()

func (s *Session) Work(id string) (work.Handle, bool)
```

`Subscribe` validates context and registers synchronously, before returning.
Its capacity-one channel signals that inspection state may have changed; multiple
commits can coalesce. Notifications have no ordering, replay, or payload guarantee.
The observer registers before its initial reads, then rereads after notifications.
Changes occurring during reads leave another notification pending.

`Close` is idempotent. Caller-context cancellation unregisters the subscription;
successful session cleanup emits its final invalidation and closes subscriptions.
Subscribing to an already closed session is rejected with `ErrSessionClosed`;
ordinary retained-state inspection remains available.

## Commit points and ownership

- Notify after agent publication/removal and status changes; task admission and
  finalization; queue admission/edit/withdrawal/application/rejection; committed
  configuration or context mutations; background work admission/completion; and
  session admission closure and completed cleanup.
- Include automatic tasks, broker delivery into history, background completions,
  child initialization/deletion, and externally requested context edits. Registering
  only `OnEvent` callbacks on initial definitions is insufficient.
- Do not read state in response to the existing pre-commit `TaskEnd`, `ModelEnd`,
  or `WorkEnd` callbacks and assume it is final. Notify at actual state mutations.
- Sending a notification never waits for a reader and allocates no history
  snapshots. Synchronize subscription registration/removal/send/close so closing
  cannot race a send. Preserve session-before-agent state locking; observer
  cleanup must not introduce an inverse lock acquisition.
- No subscribers means no observer workers or external resources. Cancellation
  cleanup can use `context.AfterFunc`; no polling loop is needed.
- Preserve existing diagnostic callbacks and their cancellation/serialization
  contracts. Observation neither replaces them nor allows observers to veto work.

`Work` returns retained background tools and child-task handles from the existing
session collection; it does not create a second registry. Root task handles remain
available through `Session.Tasks`. Lookup remains possible after the invoking agent
is deleted because previously retained work outcomes survive independently.

The common handle exposes `Snapshot`, `Cancel`, and `Done`. A host retrieving a
completed result uses its concrete `*sdk.ToolRun` or `*sdk.Task` and existing `Wait`.
Cancellation is a request; report terminal cancellation only after `Done` closes.
Canceling a child task does not delete the retained child agent.

## Host example

```go
subscription, err := session.Observe(ctx)
if err != nil {
    return err
}
defer subscription.Close()

renderSnapshot(session) // Application-owned reading/rendering function.
for {
    select {
    case _, open := <-subscription.Changed:
        renderSnapshot(session)
        if !open {
            return nil
        }
    case <-ctx.Done():
        return ctx.Err()
    }
}
```

Snapshots across multiple SDK getters are not a transactional session image.
Consumers join by stable IDs, tolerate an agent disappearing between reads, and
refresh again after intervening changes. This phase adds no revision IDs or
global snapshot lock held while copying full conversations.

## Concrete tests and acceptance

- Register before starting a gated task; after notifications, inspect retained
  history and statuses and eventually observe the completed result. Assert a
  final commit has a notification even when pre-commit callbacks already fired.
- Change a child callback or spawn a child after subscribing; both remain observable.
- Exercise queue edits, withdrawals, context edits, automatic continuation,
  background completion, and recursive deletion through public APIs.
- Stop reading while many changes occur: workers finish normally, notification
  memory stays bounded, and a later read leads to current state.
- Two subscribers act independently. Closing/canceling one leaves the other and
  the session running. Concurrent notification and cleanup are race-free.
- Work lookup retrieves the same invocation ID and result, including after agent
  deletion; unknown IDs fail lookup. Cancel a gated tool, join `Done`, and verify
  its actual terminal outcome. Observe a completed child task separately from
  the still-idle child agent.

Use channel gates and cancellation-aware fake tools. Run relevant SDK race tests
and `go vet`; no HTTP, broker service, or provider network is required.
