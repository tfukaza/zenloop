---
slug: sdk/messaging
api: sdk/messaging
aliases:
  - messaging
---

# Message delivery

Importing messaging opens no connections and starts no workers. SDK hosts explicitly construct an embedded broker and attach it to SessionConfig. Broker lifetime can span sessions, so session shutdown does not close a host-shared broker. Receipts confirm publication admission, not recipient processing. Urgent and normal lanes preserve their own ordering. Consumption handlers must save atomically or tolerate repeat delivery.

## Messaging APIs

| API or handle | Behavior |
| --- | --- |
| `SessionConfig.Messaging` | Attaches the broker that owns inbox and channel state. |
| `messaging.Broker` / `messaging.Agent` | Provides broker-wide administration and operations scoped to an agent. |
| Publication receipt | Acknowledges admission. Delivery and processing happen separately. |
| Consumption save handler | Commits delivery on success. A failed save keeps the batch available for retry. |

Messaging is optional. Construct an embedded broker and pass it to
`sdk.SessionConfig.Messaging`. Code can also connect to a shared broker.
Each runtime agent has its own registration. A broker shared across sessions is
owned by the calling application. See [the SDK example](../../../../../sdk/examples/messaging/main.go)
and [the Code broker guide](../../../code/04-guides/03-message-broker/01-run-the-message-broker.md). The
[two-session agent demo](../../../../../sdk/examples/messaging-agent/README.md) adds real SDK
delivery and selected tools with deterministic models, without API credentials.

Direct messages and channel publications return admission receipts;
receipts do not imply that the receiving agent has processed a message. Inspection
does not consume messages. Successful save callbacks commit a reserved batch;
failed callbacks retain it. In-memory history updates are not crash recovery.
See [agent lifetime and wake-up](02-session-lifecycle.md) for session integration.


The SDK accepts a host-supplied `messaging.Broker` in `sdk.SessionConfig`.
Implementations share typed message and queue schemas, lifecycle rules, and
delivery semantics. They choose their own transport, framing, authentication,
and storage. Use `messaging/messagingtest.Run` with a backend factory to check an
adapter against the embedded and Code broker contract.

## SDK delivery and configuration

`SessionConfig.Delivery` is copied at construction and applies to every agent in
that session. The zero value preserves automatic delivery and idle wakeups.
`Delivery.Limits` independently bounds each broker batch: zero fields select
32 messages, 4 MiB of bodies and 4 MiB of rendered text. Negative values fail
construction. `QueueLimits` bounds local submitted operations only; changing it
does not change broker-delivery limits.

```go
cfg.Delivery = sdk.DeliveryConfig{
    DisableIdleWakeup: true,
    Limits: sdk.DeliveryLimits{
        MaxMessages: 8, MaxBytes: 32 << 10, MaxRenderedBytes: 40 << 10,
    },
}
root.Callbacks.ShouldDeliver = sdk.DefaultShouldDeliver
root.Callbacks.FormatDelivery = func(c sdk.DeliveryContext) (string, error) {
    return sdk.DefaultFormatDelivery(c)
}
// After constructing the session with cfg:
count, err := session.DeliverPending(ctx)
```

`Agent.DeliverPending` inserts one bounded batch into retained user-role history
without starting a model task. Zero means empty or intentionally deferred. It
rejects busy/editing/scheduling, failed, stopped, deleted and closed agents.
Disabling idle wakeups gives the host control over when idle messages are
inserted; active tasks still receive urgent messages after complete tool-result
batches and normal messages at task-start/completion boundaries. Explicit starts,
local submissions and background completions remain enabled.

`BeforeDelivery` validates a nonempty reserved batch. `AfterDelivery` observes
its outcome and saved-message count, including failure after history insertion.
Per-agent `AgentCallbacks.ShouldDeliver` accepts or defers the entire reserved
batch. `FormatDelivery` returns text, whose nonempty output must fit the rendered-byte limit. `ShouldWake`
can suppress idle task admission; explicit delivery bypasses it. Nil callbacks
use the exported `DefaultShouldDeliver`, `DefaultFormatDelivery` and
`DefaultShouldWake` behavior. Default formatting includes identity, sender,
destination and unchanged body bytes. A custom formatter controls its own text
and cannot edit queued originals, previous history or provider replay.

Each callback receives independent `DeliveryContext` snapshots with the agent,
messages, resolved limits, boundary reason and task ID when present. Callback
mutations do not alter subsequent callbacks or enforced limits. Callbacks run
outside state locks under the delivery reservation and may run concurrently
across agents. Honor cancellation, synchronize captured state, and do not
synchronously reenter or wait on the same agent or broker. No configuration
files are introduced. Delivery callbacks use the normal per-agent
`Session.Update` mechanism; limits and the static idle-wakeup flag remain
session construction-time settings.

Idle decisions occur before task admission: deferral creates no task or model
request. New arrivals, that agent's eligible task boundaries and explicit checks
can reconsider deferred input; application-state changes alone do not wake it.
Unrelated agents' wakeups do not repeatedly retry the batch. Reserved idle
delivery uses a short-lived owned worker so one agent's callback cannot block
another; no polling, retry timer or persistent idle delivery worker is added. `WaitIdle` may settle with deferred/suppressed messages pending.

Formatting errors, cancellation before insertion and transcript-write errors
retain the batch. History/log insertion precedes acknowledgment. The returned
count reports messages saved even if acknowledgment later errors; such uncertainty
fails the agent to prevent blind duplicate insertion. History and broker storage
have no cross-store exactly-once transaction. Later provider failure or compaction
does not requeue delivered messages, and shutdown still discards registrations.

`BeforeDelivery` can reject a reserved batch before policy/formatting.
`AfterDelivery` observes its final disposition and saved count, including failures,
before the agent reservation is released. Each uses an independent snapshot; the
observer cannot change the outcome.

Native tracing processors observe `tracing.EventDeliveryCommitted`, `tracing.EventDeliveryDeferred`, `tracing.EventWakeSuppressed`
and idle `SchedulingFailed` diagnostics. `Event.Delivery` contains the boundary,
count and original body bytes, never bodies. Static disabled-wake notifications
have zero counts because they require no queue read. Broker observers can see
intentional policy deferral as an aborted save reservation; the SDK reports it
as deferral, not failure.

The session's `Send`, `Publish`, `CreateChannel`, `Subscribe`, `Unsubscribe`, `Channels`,
`DeleteChannel`, and `PeekMessages` operations use the calling agent's private
registration and ordinary agent authorization.
They are joined by session/agent teardown. `PeekMessages` requires positive count
and body budgets no greater than delivery limits and never drains. Unbound agents
return `messaging.ErrUnsupported`; the consumer handle stays private. A closed
agent returns `ErrSessionClosed` and a deleted agent `ErrAgentDeleted` instead,
from the moment the close or deletion is requested.

## Optional model-facing tools

Import `sdk/messaging/tools` and select individual recipes in
`Agent.Tools`. A team that only needs direct messages can select
`messagingtools.SendDM{}`. For a team using shared channels, select
`messagingtools.Publish{}` and `messagingtools.Subscribe{}`. Give
`messagingtools.CreateChannel{}` to agents that should set up channels.
Broker binding alone adds no tools.

| Recipe | Model tool | Capability |
| --- | --- | --- |
| `SendDM` | `send_dm` | Send to an agent ID |
| `Publish` | `publish` | Broadcast to a channel ID |
| `Subscribe` | `subscribe` | Join an existing channel by name |
| `CreateChannel` | `create_channel` | Create a channel and join it as the owner |
| `Unsubscribe` | `unsubscribe` | Leave and discard this member's unread channel copies |
| `ListChannels` | `list_channels` | Discover visible named channels |
| `PeekMessages` | `peek_messages` | Bounded, nondraining own-inbox inspection |
| `DeleteChannel` | `delete_channel` | Agent-authorized deletion; unread data needs `discard: true` |

All tools execute in the foreground and bind independently to the actual runtime
agent, including when recipes are shared. Strict schemas accept no sender override,
foreign-inbox inspection or consuming operation. Inspection requires positive
`max_messages` and `max_bytes` within host delivery limits. Tool publication success
means admitted, not processed. Authorization, capacity and lifecycle errors remain
ordinary tool errors; uncertain remote outcomes must not be blindly republished.

Call `send_dm` with `agent_id` and `body`. To broadcast, call `publish` with
`channel_id` and `body`. Both tools accept optional `urgency` and return
`message_id` and `recipients`. Use Code's `list_agents` to discover agent IDs.
Get a channel ID from the `channel_id` returned by `subscribe` or
`create_channel`, or from an `id` in the `channels` array returned by
`list_channels`. Pass it as `channel_id` to `publish`, `unsubscribe`, or
`delete_channel`. The `queue` field in `peek_messages` identifies the message's
channel or the destination inbox of a direct message.

In Code, a DM-only agent can select `tools: [list_agents, send_dm]`. An agent
that coordinates a shared channel can select
`tools: [create_channel, subscribe, publish]`. Agents joining a channel
prepared by the host or a teammate only need `subscribe` and `publish`.

In existing Code configurations, replace `list_queues` with `list_channels` and
`delete_queue` with `delete_channel` in tool selections and policy entries.

Run `go run ./sdk/examples/messaging-agent` for a credential-free demo.

## Broker API and defaults

- `Session.CreateChannel(ctx, name, ChannelOptions) (QueueID, error)` creates
  a channel and joins it atomically as the owner. A name already in use returns
  `ErrConflict`. The broker authorizes both creation and the initial subscription.
- `Session.Subscribe(ctx, name, ChannelOptions) (QueueID, error)` joins an
  existing channel. An unknown name returns `ErrUnknownChannel`. Compatible
  repeat subscriptions are no-ops.
- `Agent.Unsubscribe(ctx, id) error` leaves and discards that member's unread
  channel deliveries. An absent membership is a no-op for an existing channel.
- `Session.Channels(ctx)`, `Agent.Channels(ctx)`, and `Broker.Channels(ctx)`
  return `ChannelInfo` snapshots with an opaque ID, name, original owner's
  agent ID, resolved urgency and echo, subscriber count, and closing status.
  Names are case-sensitive, nonempty valid UTF-8, limited to 128 bytes.
  Results are sorted by name. Private inboxes are excluded.
- `Session.DeleteChannel(ctx, id, DeleteChannelOptions)` defaults to owner-only access.
  `Broker.DeleteChannel` is trusted host administration and bypasses agent policy.
  Neither operation can delete a private inbox.
- `Limits.MaxChannels` is required and positive, alongside the existing bounds.
  Memberships are bounded by `MaxAgents × MaxChannels`.
- `Config.DefaultChannelUrgency` defaults to `Normal` and
  `Config.DefaultChannelEcho` to false. Direct inboxes keep their separate default
  urgency (`Urgent` when unspecified). `ChannelOptions.Urgency` overrides creation
  urgency; `Echo *bool` can explicitly choose either value. Unspecified fields
  accept existing settings; explicit disagreements return `ErrConflict` without
  changing membership. Settings are immutable after creation.

Ownership belongs to the original registration, not its reusable display name.
Channels survive owner unregistration. A later agent registered under the same
name gains no ownership; the host can still administer the orphaned channel.
Recreating a deleted name generates a fresh ID; old IDs return `ErrUnknownChannel`.

## Publication and reads

Use `Session.Send(ctx, agentID, outgoing)` for a direct message. The broker resolves
the agent's active inbox and returns `ErrUnregistered` if the recipient is absent
or its registration changes before commit. Use `Session.Publish(ctx, channelID, outgoing)`
for a broadcast. A publisher need not subscribe. Recipients are the subscribers present at commit,
after publication hooks finish. Echo disabled excludes the sender. A publication
with no eligible recipients returns `ErrNoRecipients` and an empty receipt; it
retains no history for later subscribers.

Publication validates every recipient's inbox and global capacity before any
mutation. Admission is all-or-none. One immutable body and message ID are shared
across independent recipient deliveries; count/body-byte quotas charge every
recipient, including reserved saves. `Receipt.Recipients` records the fanout
(a direct message reports one). `PreparePublish` transforms content; `BeforePublish` validates the resolved
candidate; `AfterPublish` observes the receipt/error. See [callback contracts](08-agent-callbacks.md).

Each agent reads its direct and channel deliveries through the same urgent/normal
FIFO lanes. `Message.Queue` contains the channel ID for a broadcast or the resolved
inbox ID for a direct message. Late subscribers receive future publications only.
One member's consumption never drains another's copy. Snapshots and handler
projections remain independently mutable without changing broker-owned state.

Consumption returns after reservation cleanup, including when canceled. Remote
abort cleanup uses the client's bounded recovery budget and may outlast the
caller's deadline; SDK task/session wait contexts still bound waiting separately.
If abort cannot be established, the remote client closes rather than leave a
healthy handle with unknown reservation state. Session/agent teardown joins this
cleanup before unregistering. Consume commit/abort does not emit a message-arrival
notification; actual publications and channel lifecycle changes still do.

## Leaving and deletion while saves are active

Unsubscribe waits only for that member's active save batch containing the channel.
It does not close the channel or block unrelated saves/empty waiting consumers.
Successful removal atomically drops membership and unread channel deliveries;
cancellation preserves both. If deletion starts while unsubscribe waits, it
returns `ErrChannelClosing` without removing membership.

Deletion authorizes first, then marks the channel closing and waits for affected
save callbacks. It never cancels those saves. While closing:

- Publish, subscribe, unsubscribe and competing delete calls return `ErrChannelClosing`.
- Inspection remains available, including closing metadata.
- New consumption stops its eligible FIFO prefix at the first closing-channel
  message. It cannot skip that head for another message or a lower-priority lane.
  Nonwaiting reads can return zero; waiting reads sleep until removal/reopening,
  other eligible work or cancellation.

Once saves finish, ordinary deletion returns `ErrNotEmpty` if unread copies remain.
`DeleteChannelOptions{Discard: true}` explicitly permits dropping them. Successful deletion
removes the channel, memberships and remaining copies atomically, preserving
unrelated messages and reserved prefixes. Failed/canceled deletion reopens the
channel and wakes waiters without discarding data. Concurrent successful saves
still commit normally. Unregister retains its existing `ErrBusy` behavior for an
active consumer, and otherwise removes memberships and that agent's pending data.

Waits use context cancellation and notifications, without polling, timers, or idle
workers. Shutdown cancels admitted removal waits and joins active callbacks before
releasing storage.

## Hooks and access

`OperationContext.Channel` is an owned metadata snapshot; `IsOwner` compares the
original registration. Creation and subscription receive separate authorization
calls, so rejecting either leaves no partial channel. Default access permits
registered agents to discover, subscribe and publish, and only owners to delete.
Custom `Authorize` replaces this policy while registration/handle validity remains
mandatory. State is revalidated after hooks and waits.

Channel discovery checks policy per channel: `ErrDenied` hides it; other policy
errors fail the call. Host discovery/deletion bypass agent authorization. Discovery
is a snapshot and can become stale during callbacks or concurrent operations.
Channel lifecycle diagnostics include `ChannelCreated`, `Subscribed`, `Unsubscribed`,
`ChannelClosing`, `ChannelReopened`, and `ChannelDeleted`; `Published` counts logical
recipient deliveries/bytes. Hooks run outside locks, may execute concurrently,
and must honor the existing no-synchronous-reentry contract. Events omit bodies.

Run `go run ./sdk/examples/messaging` for direct publication, inspection, failed and
successful saves, broadcasts, membership, and owner deletion. The
[historical implementation plan and allocation measurements](../../../../.archive/agent-messaging-plan/02-channels-ownership.md)
remain available separately.

## Messaging across workers

A Code worker is a `zlc serve` process and can host multiple session trees. Its
agents share a broker, which is embedded by default. To exchange messages across
workers, connect them to the same broker service and namespace.

`list_agents` and the authenticated `GET /api/v1/agents` endpoint list the current
worker's agents. This keeps the roster focused on local teammates as more workers
join the broker. To send a DM to another worker's agent, pass its agent ID to
`send_dm`. The application can provide that ID or look it up on the other
worker's endpoint.

A worker can create a named channel such as `review.requests` for incoming work.
Other workers can find it with `list_channels` and publish requests. Agents handling
the requests subscribe to receive them. The listing includes `owner_id`, the
agent ID of the channel's creator. Broker policy controls visibility and access.
