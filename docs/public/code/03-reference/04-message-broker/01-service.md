---
slug: broker/api
api: code/broker
aliases:
  - broker/lifecycle
---

# Broker service

The Code broker routes messages between workers, the processes that host Code agents and their sessions. It stores inboxes and channels in Valkey. Start the broker as a separate service and connect each worker through a private Unix socket or authenticated TLS.

## Service APIs

| API | Behavior |
| --- | --- |
| `broker.Config` | Defines transport, storage, namespace, Valkey, policy, and limits. Startup snapshots the values. |
| `broker.Start` | Starts the service and returns its server handle. |
| `Server.Addr` / `Done` | Reports the listening address or signals service completion. |
| `Server.Close` | Requests shutdown and waits for cleanup with the caller's context. |

## Executable flags

| Flag | Use |
| --- | --- |
| `-data` | Absolute path to the persistent data directory. |
| `-namespace` | Namespace shared by clients (default `demo`). |
| `-valkey` | Absolute path to the Valkey executable. |
| `-socket` | Absolute path to a private Unix socket. |
| `-listen` | TLS listen address when using HTTPS. |
| `-tls-cert`, `-tls-key` | Server certificate and private key in PEM files. |
| `-tls-client-ca`, `-tls-client-identities` | Client CA and comma-separated allowed client URI SAN identities. |

## Code client and service configuration

Start the service with `broker.Start(ctx, Config{...})` and configure a private Unix
socket or authenticated TLS listener. Supply absolute data directory and Valkey
executable paths, a namespace, positive client and pending-operation limits, and
positive messaging limits. Shared policy and callbacks run in the service.
Broker and client binaries use protocol v1. Use matching binaries and a fresh
data directory when switching from a pre-reset development build. Keep the
original directory to retain its queued messages.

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
history stays on the worker that hosts the session.

Follow the broker setup guide to start the executable and connect a worker. [Broker setup](../../04-guides/03-message-broker/01-run-the-message-broker.md)
