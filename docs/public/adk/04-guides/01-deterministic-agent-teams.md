---
slug: advanced/orchestration
api: sdk
---

# Deterministic agent teams

Prepare a fixed team in Go when delegation is known ahead of time. The host can
start specialist reviews concurrently and then start the lead after their
answers enter its conversation.

You need Go 1.26+ and an OpenAI credential to run the example. The lead prints a summary after the prepared reviewers finish.

[Read the runnable Go example](../../../../sdk/examples/retained-team/main.go).

<!-- go:example -->

## Why prepare the team in Go?

When every request needs one risk review and one validation review, host code
can choose those delegates directly. `PrepareChildren` selects declared
`Agent.Subagents` recipes and creates separate conversations in request order.
An oversized or invalid batch fails before publishing any children.

```go
children, err := root.PrepareChildren(
    sdk.SpawnRequest{Name: "risk_reviewer", Instruction: "Identify risks.", RecordOnly: true},
    sdk.SpawnRequest{Name: "validation_reviewer", Instruction: "Propose checks.", RecordOnly: true},
)
if err != nil {
    return err
}
if err := workflow.StartTeam(ctx, root, children, "Summarize both reviews."); err != nil {
    return err
}
result, err := root.Wait(ctx)
```

`workflow.StartTeam` calls `Start("")` on each child to run its prepared
instruction, waits for those runs, and then starts the lead. The lead records
any queued answers before its first model call. `RecordOnly` allows the parent to collect answers without waking an idle
lead early. This matters when the lead already has a conversation from a
previous assignment. Reports arrive through the parent's history in delivery
order.

## Waiting and follow-ups

`root.Wait(ctx)` waits for its subtree to settle, including automatic summaries,
and returns the root's latest result. `child.Wait(ctx)` applies the same rule to
that child's subtree. It does not wait for the parent or unrelated siblings.
The wait context controls only waiting; canceling it does not cancel execution.
Waiting on an unstarted session returns `ErrNotStarted`.

An open, healthy child can accept follow-ups:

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

The existing conversation is retained. Later child results also enter the parent's conversation.
With `RecordOnly`, the host still decides when to start an idle parent.
Repeated waits return retained results until further work completes. A later submission can start new work.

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
