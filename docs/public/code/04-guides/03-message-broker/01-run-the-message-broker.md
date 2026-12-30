---
slug: broker
aliases:
  - broker/operations
---

# Run the message broker

Run one broker service and connect Code workers to it. Agents on workers in the same broker namespace can send each other direct messages and use shared channels.

You need Go 1.26+, a Valkey executable, and a private data directory. A local worker can connect over a Unix socket. For a separate host, prepare the server and client certificates for mutual TLS.

## Start the service

From the repository root, build the executable, create a private directory, and
start the broker. Use a persistent private directory in place of the temporary
one below when you need messages to survive a restart.

```sh
mkdir -p bin
go -C code/broker build -o ../../bin/zlc-broker ./cli
broker_dir=$(mktemp -d /tmp/zenloop-broker.XXXXXX)
bin/zlc-broker -socket "$broker_dir/broker.sock" -data "$broker_dir/data" \
  -valkey /absolute/path/to/valkey-server -namespace demo
```

## Connect a Code worker

In a second terminal, start a Code worker with the same namespace and the
absolute socket path printed by the service.

```sh
zlc serve --cwd /path/to/project --broker-namespace demo \
  --broker-socket /absolute/path/to/broker.sock
```

To join a TLS listener, supply the HTTPS origin, trusted CA, and the client
certificate and key. The certificate identity must be allowed by the broker.

```sh
zlc serve --cwd /path/to/project --broker-namespace NAME \
  --broker-endpoint https://broker.example:8443 --broker-ca ca.pem \
  --broker-cert client.pem --broker-key client-key.pem
```

The supervising process writes the usual `{"token":"..."}` startup line to
`zlc serve` and keeps stdin open for the worker's lifetime. After the worker
joins the broker it writes its API readiness record. Each worker lists its own
agents. For a cross-worker DM, use the recipient's agent ID from its worker.
Shared channels are discoverable through the broker.

## Run the SDK client example

Start the service with a private Unix socket and `-namespace demo`. From the
repository root, set `BROKER_SOCKET` to that socket's absolute path and
`OPENAI_API_KEY` to your provider credential, then run
`go run ./docs/examples/broker`. The example sends the agent an instruction by ID before asking the model to use it. [SDK client example source](../../../../examples/broker/main.go)

For a reviewer and lead in separate processes, follow [Run the two-process demo](02-run-the-two-process-demo.md). For transport options, limits, and lifecycle behavior, see the [broker configuration reference](../../03-reference/04-message-broker/01-service.md#code-client-and-service-configuration).

## Troubleshooting

| Symptom | Check |
| --- | --- |
| The broker cannot start | Confirm absolute Valkey and data paths, private directory permissions, and exclusive ownership of the data directory. |
| The worker fails to join | Check namespace, socket access, or TLS certificate identity. The worker prints readiness after connecting. |
| A publication fails | Check client, pending-operation, and message-size limits on the broker. |
| A worker loses registrations | Check heartbeat and lease expiry. Restore any interrupted Code work from the worker's session state. |

For deterministic integration checks, set `ZENLOOP_TEST_VALKEY_BINARY` to your Valkey executable and run `python3 code/broker/scripts/test-integration.py` from the repository root.
