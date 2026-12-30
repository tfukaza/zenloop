---
slug: broker/architecture
---

# Message broker

The broker lets Code sessions exchange messages while keeping their own conversations. Sessions in one backend can use its in-process broker. To connect sessions in separate backends, both backends can join the same broker service.

## Broker placement

The service owns the shared namespace for inboxes, channels, and pending deliveries. Each Code backend still runs its sessions locally. For example, a session that finishes an implementation can send a review request to a session running in another backend.

```mermaid
flowchart TD
accDescr: Two Code backends connect to one shared broker service and run their own sessions.
    A[Code backend A] --- Broker[Broker service]
    B[Code backend B] --- Broker
```

## Message delivery

A direct inbox receives messages for one agent. A channel creates a separate delivery for each eligible member. A publication receipt reports which deliveries the broker accepted. Each recipient consumes its copy independently, so one session can process the publication while another is still busy.

## Reservations and retries

When a client consumes a batch, the broker reserves those deliveries while the client handles or saves them. The broker acknowledges the batch after the client saves it. If the save fails, the batch becomes available for retry. A handler that writes to another system may see the same delivery again if that write succeeds and the save fails.

Unsubscribing waits for the member's active saves, then drops its unread deliveries. Deleting a channel waits for affected saves and requires an explicit discard request if unread copies remain.

[Run the message broker](../04-guides/03-message-broker/01-run-the-message-broker.md)
