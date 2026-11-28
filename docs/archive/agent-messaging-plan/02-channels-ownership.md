# Phase 2: Channels, membership, and ownership

Status: implemented and independently reviewed on the embedded broker. Phase 3
remains a separate review checkpoint. See the [shared design](../../plans/agent-messaging-plan.md).
This work extends the broker API; it adds no networking, configuration loader,
agent tools, or SDK scheduling behavior.

Inspired by **Kaleado's [nqueue](https://github.com/Kaleado/nqueue) and
[nchat](https://github.com/Kaleado/nchat)**; the Go implementation is independent.
Attribution also lives in the `sdk/messaging` package documentation.

## API and defaults

- `Agent.Subscribe(ctx, name, ChannelOptions) (QueueID, error)` creates a missing
  channel and joins it atomically. The first subscriber owns it. Compatible repeat
  subscriptions are no-ops; concurrent first subscriptions converge on one channel.
- `Agent.Unsubscribe(ctx, id) error` leaves and discards that member's unread
  channel deliveries. An absent membership is a no-op for an existing channel.
- `Agent.Queues(ctx)` and `Broker.Queues(ctx)` return channel snapshots with opaque
  ID, name, original owner name, resolved urgency/echo, subscriber count and closing
  status. Names are case-sensitive, nonempty valid UTF-8, limited to 128 bytes.
  Results are sorted by name. Private inboxes are excluded.
- `Session.DeleteQueue(ctx, id, DeleteOptions)` defaults to owner-only access.
  `Broker.DeleteQueue` is trusted host administration and bypasses agent policy.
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
Recreating a deleted name generates a fresh ID; old IDs return `ErrUnknownQueue`.

## Publication and reads

A publisher need not subscribe. Recipients are the subscribers present at commit,
after publication hooks finish. Echo disabled excludes the sender. A publication
with no eligible recipients returns `ErrNoRecipients` and an empty receipt; it
retains no history for later subscribers.

Publication validates every recipient's inbox and global capacity before any
mutation. Admission is all-or-none. One immutable body and message ID are shared
across independent recipient deliveries; count/body-byte quotas charge every
recipient, including reserved saves. `Receipt.Recipients` records the fanout
(direct inbox publication reports one). `BeforePublish` runs once per publication.

Each agent reads its direct and channel deliveries through the same urgent/normal
FIFO lanes. `Message.Queue` identifies the original destination, not the reader's
inbox. Late subscribers receive future publications only; one member's consumption
never drains another's copy. Snapshots and handler projections remain independently
mutable without changing broker-owned state.

## Leaving and deletion while saves are active

Unsubscribe waits only for that member's active save batch containing the channel.
It does not close the channel or block unrelated saves/empty waiting consumers.
Successful removal atomically drops membership and unread channel deliveries;
cancellation preserves both. If deletion starts while unsubscribe waits, it
returns `ErrQueueClosing` without removing membership.

Deletion authorizes first, then marks the channel closing and waits for affected
save callbacks. It never cancels those saves. While closing:

- Publish, subscribe, unsubscribe and competing delete calls return `ErrQueueClosing`.
- Inspection remains available, including closing metadata.
- New consumption stops its eligible FIFO prefix at the first closing-channel
  message. It cannot skip that head for another message or a lower-priority lane.
  Nonwaiting reads can return zero; waiting reads sleep until removal/reopening,
  other eligible work or cancellation.

Once saves finish, ordinary deletion returns `ErrNotEmpty` if unread copies remain.
`DeleteOptions{Discard: true}` explicitly permits dropping them. Successful deletion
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

Agent discovery checks policy per channel: `ErrDenied` hides it; other policy
errors fail the call. Host discovery/deletion bypass agent authorization. Discovery
is a snapshot and can become stale during callbacks or concurrent operations.
Lifecycle diagnostics add `QueueCreated`, `Subscribed`, `Unsubscribed`,
`QueueClosing`, `QueueReopened`, and `QueueDeleted`; `Published` counts logical
recipient deliveries/bytes. Hooks run outside locks, may execute concurrently,
and must honor the existing no-synchronous-reentry contract. Events omit bodies.

## Demo and verification

Run `go run ./sdk/examples/messaging`. The example demonstrates direct publication,
non-draining inspection, failed/successful saves, two independent broadcast copies,
unsubscribe, unread-deletion rejection, and owner deletion.

```go
func publishTeam(ctx context.Context, lead, reviewer, worker messaging.Agent) (messaging.Receipt, error) {
    team, err := reviewer.Subscribe(ctx, "team", messaging.ChannelOptions{})
    if err != nil {
        return messaging.Receipt{}, err
    }
    if _, err = worker.Subscribe(ctx, "team", messaging.ChannelOptions{}); err != nil {
        return messaging.Receipt{}, err
    }
    return lead.Publish(ctx, team, messaging.Outgoing{Body: "Review the implementation."})
}
```

Deterministic broker tests cover fanout timing/independence, quota atomicity,
options, policy, stale identities, removal fencing, rollback, FIFO preservation,
reservation mutation, cancellation, panic cleanup and shutdown. Independent test
review precedes implementation; separate implementation review follows it.

Allocation measurements below use Go 1.27.3, macOS arm64 / Apple M4, three samples
of 100 iterations, without the race detector. Warmed broadcast includes one publish
and all recipient saves; setup and payload generation are excluded. Values are
allocation traffic per cycle, **not retained heap or process RSS**.

| Recipients | 1 KiB body, B/op | 16 KiB body, B/op | Allocs/op |
| --- | ---: | ---: | ---: |
| 1 | 2,512 | 17,872 | 22 |
| 8 | 9,568 | 24,928 | 113 |
| 32 | 33,760 | 49,120 | 425 |

Increasing body size adds exactly 15,360 B/op at every fanout, consistent with one
body copy rather than one per subscriber. Per-recipient message headers and save
operations still grow with fanout. Construction + registration + joined teardown
allocates about 2.4/32.9 KiB for 1/32 empty inboxes, versus 3.9/57.8 KiB with
one shared channel membership each.
The whole-process <32,000,000-byte RSS target still requires the later integrated
resource gate; these allocation benchmarks do not establish it.

Reproduce with:

```sh
go test ./sdk/messaging/embedded -run '^$' \
  -bench 'Benchmark(Broadcast|EmptyMemberships|EmptyInboxes|PublishConsume)$' \
  -benchmem -benchtime=100x -count=3
```
