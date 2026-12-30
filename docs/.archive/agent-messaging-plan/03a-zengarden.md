# Phase 3A: ZenGarden direct inboxes

Historical Phase 3A contract: this phase added an optional local service and
standard-library SDK client. The current [Phase 3B service](03b-channels.md) requires
a fresh version 2 store; Phase 3A stores are not migrated.
 The runnable
[demo and configuration reference](../../../garden/README.md) covers startup,
restarts, tests and resource reproduction.

Inspired by **Kaleado's [nqueue](https://github.com/Kaleado/nqueue) and
[nchat](https://github.com/Kaleado/nchat)**; independently implemented in Go.

## API and ownership

`zengarden.Start(ctx, Config)` owns a private Valkey and Unix listener, and
`remote.New(ctx, Config)` implements the existing `messaging.Broker` and
`messaging.Agent` interfaces. The service/Valkey library stays in a nested module;
importing the root SDK adds neither dependency nor runtime workers. Construction
is explicit and configuration uses Go values. No automatic backend migration.

Direct inboxes preserve urgency/FIFO, byte-exact body and identity strings,
non-draining Peek, batch limits, atomic quotas and reserved consumption. Sender
handles bind both client credentials and an opaque inbox identity. Duplicate
agent names are namespace-wide; unregister is scoped to the calling client's
registrations. Channels/discovery/deletion return `messaging.ErrUnsupported`.

Shared authorization, BeforePublish and diagnostic events run inside ZenGarden,
outside state locks. Applications retain the callback concurrency and no-reentry
contracts. State is revalidated after callbacks. Standard messaging/context error
identities cross the wire; arbitrary application error identities cannot. Local
handler errors still preserve their original identity. Diagnostic text is bounded.

One client per process owns at most two control connections and one persistent
notification connection. No connection or network worker is allocated per agent.
Ordinary operations are serialized, bounding the recovery journal to one previous
result per client. Heartbeat writes do not rewrite message-bearing results.

## Durable operations and saves

Message bodies live in urgency-specific Valkey Streams. Metadata, queue mutations,
accounting and the operation result commit together. AOF uses `appendfsync always`
and retains fsync during rewrite. Success confirms local durable storage, subject
to the storage device/filesystem's fsync guarantees; there are no replicas.

Each established client supplies monotonic operation sequences up to 2^53-1.
The service persists the last fingerprint/result. Repeating it reconciles the same
outcome; altered content, retired sequences, gaps and exhaustion fail closed. A
subsequent sequence acknowledges the previous result. No consumed-message history
is retained, and this mechanism is not a processing-acknowledgment API.

A canceled submitted operation retains its serialized slot while the client
reconciles. Resolve-only requests return the recorded result or durably retire an
uncommitted operation as canceled, without executing it. A caller that stops
waiting can receive `remote.OutcomeUnknownError`; it must not assume the operation
failed and publish a replacement. An uncertain storage reply stops the service
and requires reload/reconciliation before advancing sequences.

Consume owns a persisted busy token, including while waiting on an empty inbox.
It reserves bounded stream entries, runs the handler locally with an owned batch,
and commits exactly those entries after success. Public Notifications and internal
consumer wakeups are independent. Handler error/panic retains the originals and
releases the token. Successful saves receive bounded finalization even when the
caller was just canceled. Canceling a waiting/submitted consume may leave bounded
background cleanup; the local consumer remains busy until that cleanup completes.

Service restarts preserve the token and saved outcome. The live client never
reruns a successful handler merely because a commit reply was lost. Queue commits
are not transactions with external storage. Client-process crashes and restoration
of conversation history are unsupported; do not claim exactly-once external saves.

## Liveness, recovery and cleanup

Notifications are advisory push wakeups with no bodies. Subscribe before checking
pending work and rescan after reconnect to avoid lost wakeups. There is no message
polling. A single notification coordinator reconnects with jittered 100 ms–2 s
backoff; default recovery budget is 30 seconds. Operation cancellation can stop
waiting sooner. Notification channels stay open during recovery and close on
terminal failure; terminal errors also match `messaging.ErrClosed`.

Each process sends one heartbeat every five seconds by default. The persisted
lease defaults to sixty seconds. These are liveness timers, not message polling.
Restart/authentication checks overdue leases before allowing renewal. Expiry
fences the client, discards its registrations/unread inboxes/reservations and
reclaims quotas. Previously published messages in other live clients' inboxes
remain. Old credentials cannot resurrect expired state. An already completed
external save cannot be undone by lease expiry.

ZenGarden starts/adopts only its verified private Valkey, locks the data directory,
and preserves it across service shutdown. Runtime directories are owner-only and
sockets are mode `0600`; all same-user processes are trusted. TCP, TLS, remote
containers and A2A require a later security review. Startup readiness retries and
lease timers do not add steady-state message polling.

Closing a client cancels and joins its work, then attempts bounded idempotent
teardown. Failed teardown is reclaimed by lease expiry. It never stops shared
ZenGarden or removes other clients' inboxes. Closing the service joins callbacks,
stops its Valkey, and preserves durable state. Restart requires the same store and
compatible typed configuration; absent/expired client records fail terminally.

## Validation boundary

Shared embedded/remote contracts and real-Valkey fault tests cover ordering,
quotas, snapshots, hooks, cancellation/panic, lost replies, reservations, lease
expiry, stale sequences, service/Valkey SIGKILL recovery and fake-model SDK
scheduling. The service module has its own CI compile/race/vet checks; root build
checks enforce the SDK's isolation from the Valkey/service dependency.

The [resource report](../zengarden-evaluation.md) records each client's observed
post-readiness peak plus the shared service/Valkey,
including AOF rewrite and disk I/O when available. Its idle sessions and raw inbox
bursts are intentionally smaller than Phase 4's integrated provider/tool workload.
A favorable idle result does not establish the full-process <32,000,000-byte goal.
