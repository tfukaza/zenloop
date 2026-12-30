---
slug: sdk/architecture/agent-messaging
---

# Agent messaging

Messages let agents coordinate while keeping separate conversations and working at different speeds. A direct message goes to an agent's inbox using its agent ID. Publishing to a channel queues a copy for each eligible subscriber. Subscribing requires an existing channel. The host can give an agent a separate tool to create channels.

## Workers

An agent worker is a process that hosts agents and their sessions. Workers connected to the same broker namespace can exchange messages. ZenLoop Code keeps each worker's agent roster local so a growing deployment does not crowd out teammates. A worker can expose a named channel as its point of contact. If the sender already knows a remote agent's ID, it can use a direct message.

## Delivery boundaries

The broker holds a message until the recipient can take it into its conversation. Urgent messages can steer an active agent between turns, after a complete tool batch. Normal messages can arrive when a task starts or is about to finish. Either can wake an idle agent when wakeups are enabled.

```mermaid
flowchart LR
accDescr: A sender publishes to a broker inbox or channel. The recipient takes the queued message into its conversation at a delivery boundary.
    Sender[Sender] --> Broker[Broker inbox or channel]
    Broker --> Boundary[Delivery boundary]
    Boundary --> Conversation[Recipient conversation]
```

[Message delivery reference](../../03-reference/03-runtime/10-message-delivery.md)
