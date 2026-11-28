# Agent messaging

Related sessions can coordinate by sending messages. A broker owns the messaging objects through which they communicate. A direct inbox targets one agent. A channel lets its members receive independent deliveries of a publication.

Publication reports what the broker accepted. A recipient processes each delivery separately. The ADK integrates delivery with the owning session's scheduling rules. The host can supply an in-process broker or choose an implementation that connects separate processes.

Spawned children keep their own histories. Messaging lets one child report progress or pass a result without merging its conversation into another agent's.

- [Message delivery reference](../messaging.md)
- [Code Broker architecture](../../code/broker/architecture.md)
