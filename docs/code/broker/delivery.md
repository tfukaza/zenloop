# Broker delivery

An inbox receives direct messages for one agent. A channel creates an independent delivery for each eligible recipient. A publication receipt reports the recipients whose deliveries were accepted. Each recipient processes its delivery separately.

When a client consumes a batch, the broker reserves it while the client handles or saves the messages. A failed save leaves the deliveries available for another attempt. The application must account for retries when its handler also saves data outside the broker.

Unsubscribing waits for the member's active saves, then drops that member's unread channel deliveries. Deleting the channel waits for affected saves. If unread copies remain, deletion requires an explicit discard request.

- [Message delivery reference](../../sdk/messaging.md)
- [Broker clients](clients.md)
