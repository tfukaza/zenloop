# Feature-owned system notices

**Implemented in the SDK.** Use notices for continually changing state that the
model may need on successive requests. A TODO list, countdown, or list of
currently running work can use a notice. Changes to tools, skills, MCP servers,
agents, and channels use [retained runtime records](runtime-context.md).
Configuration rejection and task continuation also use typed runtime events.

## Registration

Each agent session has a live notice registry. A feature owns its registration
through a handle:

```go
notice, err := session.RegisterSystemNotice(sdk.SystemNoticeSpec{
    Key: "review/progress",
    Text: "Review jobs running: 2",
})
if err != nil { return err }
defer notice.Close()
```

The key must be unique among active registrations in that session. `Set`
replaces the text, and an empty string temporarily suppresses it. `Close`
withdraws the notice and is idempotent. A stale handle cannot change a later
registration with the same key. Supplying the active task ID expires the
registration when that task finishes. Other registrations last through the
agent's lifetime. Hosts re-register their notices after restore.

## Snapshot and projection

The SDK takes one snapshot per primary request after context preparation. A
concurrent edit after the snapshot appears in a later request. Registered
notices are emitted in registration order after computed `PrepareContext`
notices and the built-in running-work notice. Background work is computed from
its authoritative state and disappears when the running set is empty.

The SDK projects notices through the developer role, a provider-supported
in-conversation system role, or a labeled user message. The `[System notice]`
label identifies the content at each projection. Only trusted host code or
built-in runtime features supply these snapshots.

The active snapshot is excluded from history, checkpoint exports, and summary
inputs. It counts once toward the primary request budget, including when built-in
compaction verifies replacement size. Each subsequent primary call obtains a
fresh snapshot. Notice text incurs an input charge on each request. Frequency
of changes, provider cache hits, and how long each notice remains registered
affect session cost. See the [placement experiment](../../experiments/prompt-placement/README.md).
