---
slug: broker/tutorial
---

# Run the two-process demo

The reviewer and lead run as separate workers. They connect to one broker over a private Unix socket and exchange messages on a shared channel.

## Start the service

Use Go 1.26+ on macOS/Linux and a Valkey executable. Tests use Valkey 9.1.3.
Start with a fresh data directory. From the repository root:

```sh
broker_dir=$(mktemp -d /tmp/broker-demo.XXXXXX)
go -C code/broker run ./cli \
  -socket "$broker_dir/broker.sock" -data "$broker_dir/data" \
  -valkey /absolute/path/to/valkey-server
```

In a second terminal, use the actual socket path:

```sh
go -C code/broker run ./examples/demo -socket /tmp/broker-demo.XXXXXX/broker.sock
```

The reviewer registers two subscribers and prints their team channel. In another
terminal, publish to that channel:

```sh
go -C code/broker run ./examples/demo -socket /tmp/broker-demo.XXXXXX/broker.sock \
  -role lead -queue THE_PRINTED_CHANNEL_ID
```

The demo shows failed-save retention, independent broadcast copies, unread deletion
rejection, unsubscribe, owner deletion and trusted host cleanup of an orphan.
Add `-pause 10s` to the reviewer and restart ZenLoop Code Message Broker during the save to exercise
recovery. Restart with the same data directory/configuration within the recovery
and lease budgets. For an abrupt-crash demonstration, build/run the service binary
directly rather than killing the `go run` parent. Ctrl-C stops the service and its
owned Valkey while preserving durable data.

[Run the SDK client example](01-run-the-message-broker.md#run-the-sdk-client-example) · [Cross-process messaging demo with containers](03-cross-process-messaging-demo.md)
