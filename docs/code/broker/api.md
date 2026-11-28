# Code Broker reference

The service API consists of Config, Start, and Server lifecycle operations. Remote broker operations implement the SDK messaging contract. CLI flags configure service transport, storage, Valkey, and limits. The reference below is derived from exported source and the executable's own flag definitions.

See the [SDK client setup](../broker.md#run-the-sdk-client-example) before running the example.

The executable prints its flag reference with `zlc-broker -h`.

## Code client and service configuration

Construct `brokerclient.New(ctx, brokerclient.Config{SocketPath: path, Namespace: "demo"})` and
pass the broker to the Code session bindings, or call broker and agent methods
directly. Share one client per backend. Closing a client releases its registrations
while the service remains available. Unregister targets that client's registrations.
Agent handles bind sender identity to their original registration.

Broker coordinates [readable identities](../../sdk/identities.md) across its connected
processes. Clients reserve
up to 32 three-word IDs at a time; the service persists per-word-triple counters
before acknowledging reservations. Unused IDs are never recycled. Inbox, channel,
and message IDs use the same authority, with their kind as a prefix. Counters survive
service restarts and outlive agent deletion. Separate Broker stores are separate ID
namespaces. The word vocabulary is fixed within a store version; changing it requires
a new store version. Each SDK session caches its reservations in batches of 32.

Start the service with `broker.Start(ctx, Config{...})` and configure a private Unix
socket or authenticated TLS listener. Supply absolute data directory and Valkey
executable paths, a namespace, positive client and pending-operation limits, and
positive messaging limits. Shared policy and callbacks run in the service.
Consumption handlers run in their client processes. Connected hosts can administer
channels, and agent methods apply the configured policy.

Defaults remain heartbeat 5s, lease 60s, client recovery 30s, channel urgency Normal and
echo disabled. Server batches default to 64 messages and max(256 KiB,MaxMessageBytes).
Caller read budgets may be smaller. Batches are capped at 16,384 messages/16 MiB;
messages must fit the service byte budget. Channel listings must fit the bounded
frame size. All limits/configuration are snapshotted Go values, with no live setters
or configuration files. Demo limits are Go constants, including 64 pending channel
operations.

Each publication stores one body, referenced by deliveries and unresolved read
results. Shared-body admission/accounting/journal updates commit atomically with
AOF fsync before success. Public unsubscribe/delete waits release the client's
control slot while saves complete, use push notifications, and persist across
service restarts. Canceled lifecycle calls can return before bounded background
cleanup reopens their fence. No per-channel workers, message polling or weaker
durability mode.

Directories must be private and owned by the current user. Unix sockets use mode
`0600`. The broker starts or adopts its verified socket-only Valkey and locks the
data directory. TLS connections require a client certificate with an allowed
identity. Leases belong to each live client. Expiry discards its inboxes and
memberships while preserving channels and other clients' deliveries. Conversation
history stays in the Code backend that hosts the session.
