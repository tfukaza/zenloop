---
slug: advanced/orchestration
api: sdk
---

# Deterministic agent teams

Prepare a fixed team in Go when delegation is known ahead of time. Spawn stores each assignment without making model calls. Starting the root recursively starts its prepared descendants, runs sibling reviews concurrently, and waits for all reviews before asking the lead to summarize.

You need Go 1.26+ and an OpenAI credential to run the example. The lead prints a summary after the prepared reviewers finish.

[Read the runnable Go example](../../../../sdk/examples/retained-team/main.go).

<!-- go:example -->

## Why prepare the team in Go?

When every request needs exactly one risk review and one validation review, asking
the lead to choose those same delegates spends a model call on a fixed decision.
Prepare both child sessions with `Spawn`, then call `Start` on the root. The SDK
runs the sibling reviews concurrently and gives the lead both terminal results
before its first model call.

`SpawnRequest.Name` selects a declared `Agent.Subagents` recipe; `Instruction`
is the child's stored initial assignment. `Spawn` returns one `*sdk.Session` per
request, in request order. It does not call a model. Repeated recipe names create
distinct child conversations. Empty batches are rejected.

The handles expose the same API, but ownership follows the tree: `Wait`, work
inspection, and state snapshots are scoped to the target subtree. `Observe`
subscriptions close with their target session; shared-runtime activity can cause
extra coalesced invalidations, so reread the scoped snapshots. `Files` and
`WorkingDir` expose shared runtime resources, and `SetWorkLimits` changes the
shared runtime budget. A child must not close the borrowed filesystem.

## One API for roots and children

```go
func (s *Session) Spawn(requests ...SpawnRequest) ([]*Session, error)
func (s *Session) Start(instruction string) error
func (s *Session) Wait(ctx context.Context) (TaskResult, error)
func (s *Session) Close(ctx context.Context) error
```

Starting a conversation recursively starts its already prepared, never-started
descendants. It does not create every registered recipe. Completed children are
not restarted; already running children are joined. Each parent waits for its
participating children before its own model call. New input stays queued while
that barrier is active.

Starting a child directly before its parent has successfully started returns
`ErrParentNotStarted`. A recursive start admits the parent first, so it can start
its children without violating that rule. Unknown recipes, invalid batches,
insufficient capacity, and initialization failures reject admission without
launching a partial batch.

A failed or canceled child counts as terminal. Its siblings continue, and the
parent receives the child's status and error so it can explain an incomplete
review instead of inventing findings. Results are delivered once in request order.

## Waiting and follow-ups

`root.Wait(ctx)` waits for its subtree to settle, including automatic summaries,
and returns the root's latest result. `child.Wait(ctx)` applies the same rule to
that child's subtree. It does not wait for the parent or unrelated siblings.
The wait context controls only waiting; canceling it does not cancel execution.
Waiting on an unstarted session returns `ErrNotStarted`.

After the parent has started once, an open, healthy child can accept follow-ups:

```go
if err := children[0].Start("Expand on the rollback risks."); err != nil {
    return err
}
review, err := children[0].Wait(ctx)
if err != nil {
    return err
}
fmt.Println(review.Text)
```

The existing conversation is retained. Later child results notify the parent
automatically; the initial group does not permanently bind the children together.
Repeated waits return retained results until further work completes. Quiescence
is a barrier for current work, not a guarantee against future submissions.

## Shutdown is separate from waiting for an answer

`Close` cancels and joins the target subtree while retaining inspection history.
Closing a child leaves its parent, siblings, and shared resources alive. Root
shutdown releases the shared runtime resources after owned work joins.
`Cancel` requests shutdown without waiting; `WaitClosed` and `Done` observe its
completion. Never synchronously join shutdown from an owned tool or callback.

The introductory [agent team example](../03-reference/04-agent-teams.md) instead lets the model
choose when to delegate using `spawn_agent`. That tool creates and starts children
immediately during a running parent task. See [lifecycle and cancellation](../03-reference/03-runtime/02-session-lifecycle.md)
for complete shutdown and deletion contracts.
