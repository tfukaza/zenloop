# Phase 3B: Durable channels in ZenGarden

Status: implemented and independently reviewed. The subsequent
[integrated resource gate](../zengarden-integrated-evaluation.md) is evaluated;
its heavier workloads still exceed the per-client RAM target.

Phase 3B implements the embedded channel contract through the optional remote
broker. See the [embedded behavior](02-channels-ownership.md), [service setup](../../../garden/README.md),
and [Phase 3A's historical resource report](../zengarden-evaluation.md).

Inspired by [Kaleado/nqueue](https://github.com/Kaleado/nqueue) and
[Kaleado/nchat](https://github.com/Kaleado/nchat); independently implemented in Go.

## API and configuration

The existing `messaging.Agent` methods Subscribe, Publish, Queues, Unsubscribe and
DeleteQueue work remotely. Broker.Queues and Broker.DeleteQueue provide trusted
host administration; all clients in this local same-user prototype are trusted
hosts. Agent deletion defaults to the original owner's registration, with optional
service-side authorization. Agent discovery filters denied channels; host discovery
bypasses agent policy. Private inboxes cannot be deleted through this API.

Subscribe atomically creates and joins a missing channel. Repeated compatible
subscriptions are idempotent, concurrent creation converges, and explicit setting
conflicts return ErrConflict without membership changes. Defaults remain normal
urgency and no echo. Names are nonempty valid UTF-8, case-sensitive, at most 128
bytes. Channel options and returned snapshots are independently owned.

Ownership uses the original opaque inbox identity. Unregistering or expiring an
owner does not transfer ownership or delete the channel. A replacement agent with
the same name does not inherit rights; trusted hosts can administer orphaned
channels. Recreating a deleted name gives a new queue ID.

Service configuration requires positive MaxPendingChannelOperations alongside
existing positive limits. The example supplies 64. It bounds pending lifecycle
state, returning ErrFull before taking a fence when exhausted. MaxChannels also
bounds discovery; startup rejects a configuration whose complete channel response
would exceed the protocol frame bound. No channel state is preallocated to maxima.

## Shared payloads and durable admission

Every publication, direct or broadcast, stores one immutable body in Valkey.
Inbox streams retain references. A broadcast selects current members at commit,
after hooks and identity revalidation; publishers need not subscribe. No echo
excludes the sender's registration. Late subscribers receive future messages only.
Zero recipients returns ErrNoRecipients.

All recipient/global capacity checks precede mutation. Admission atomically stores
one payload, every delivery reference, accounting, and the publication result.
Success follows AOF fsync. One message ID spans the independent recipient copies,
and Message.Queue remains the original channel destination. Logical pending count
and body-byte limits charge every recipient, including reserved saves and empty
bodies' message counts. No relaxed durability or write batching was added.

Read selection applies byte/count/urgency/fence limits inside Valkey before bodies
cross the socket. Go service state holds metadata, not a retained cache of bodies.
A payload stays while pending deliveries or unresolved read results reference it.
Recovery journals retain message IDs, not duplicate bodies. Advancing a sequence
atomically releases old replay pins and acquires any new ones; reading the same
publication again cannot transiently free it.

A lost Peek reply can replay its exact body after host deletion removed its channel
and unread deliveries. Replay pins do not consume pending-delivery quotas; their
retention is bounded by client count and read-result limits. Acknowledgment, expiry,
or client teardown releases pins. The final reference removes the body and header.
There is no retained chat history or transaction with external conversation storage.

## Lifecycle waits and recovery

Unsubscribe waits only for the member's active reservation containing this channel,
then atomically removes membership and unread copies. Unrelated saves and empty
waiting consumers do not block it. Deletion first establishes a durable closing
fence and waits for affected saves without canceling them. Inspection stays available;
new consumption stops its FIFO prefix at a closing-channel entry rather than skipping
it. New channel mutations reject with ErrQueueClosing.

After saves finish, ordinary deletion rejects remaining unread copies with
ErrNotEmpty and reopens the channel. Discard explicitly removes them. Cancellation
before final completion schedules restoration of membership/availability; bounded
cleanup can continue after the caller returns, so a fence may remain temporarily
visible. Committed outcomes remain authoritative. An unsubscribe waiting when deletion starts observes that fence even
if deletion subsequently reopens or removes the channel.

Internally, begin/finish/cancel steps use a durable, scoped operation token and the
existing sequence journal. Public waits release the control slot, allowing saves
from the same client to commit. Lifecycle notifications have their own wakeup and
do not steal public inbox notifications. A Pending finish never wakes itself;
there is no message polling or worker per channel. Healthy waits follow caller
contexts and may exceed the reconnect budget.

Restart restores memberships, reservations, fences, payload counts and lifecycle
operations. Lost replies reconcile the original outcome. Cleanup matches client,
actor, queue and token; stale cancellation cannot reopen another operation's fence.
Unregistering an actor cancels its pending operations and reopens its fences.
Client expiry removes its memberships/unread deliveries/replay pins and owned
intents, preserving channels and other clients' deliveries. Existing five-second
heartbeats, sixty-second leases and thirty-second recovery defaults remain.

## Version boundary and validation

Protocol/store version 2 requires a fresh directory. Phase 3A stores and incompatible
clients are rejected explicitly; no migration, reset or automatic data deletion.
Drain or retain the old store separately before selecting a new directory.

Shared embedded/remote tests cover parity and lifecycle behavior. Real-Valkey fault
tests exercise dropped replies, scoped cancellation, replay pins, owner departure,
lease expiry and service/Valkey SIGKILL while saves are active. Deterministic fake
models verify separate SDK histories without inference. Independent test-design
and implementation reviews accompany race tests, vet, build checks and the demo.

The [resource report](../zengarden-channels-evaluation.md) covers startup sampling, 1/8/32-recipient fanout, rewrites with
pending data and replay pins, and six broadcasts over thirty seconds. Shared payload
bytes must not grow with recipient count. Sparse latency includes driver dispatch
and sequential inbox draining; it is not a preblocked consumer or full SDK latency.
The separate [integrated resource gate](../zengarden-integrated-evaluation.md)
now evaluates SDK/provider/tool histories and records the remaining RAM failures.
