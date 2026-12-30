---
slug: broker/clients
api: code/brokerclient
---

# Broker clients

Construct one remote broker client per Code worker and share it across that worker's sessions. A private Unix socket is suitable for the same user on one host. HTTPS requires a trusted server certificate and a client certificate whose URI identity the service allows. Closing a client releases its registrations and leaves the service available.

## Client APIs

| API or setting | Behavior |
| --- | --- |
| `brokerclient.Config` | Selects a socket path or a TLS endpoint and the shared namespace. |
| `brokerclient.New` | Connects a client owned by the worker context. |
| `code.Bindings.Messaging` | Supplies the remote broker to Code sessions from Go. |
| `brokerclient.Client.Close` | Releases this client's registrations and closes its connection. |

Agent handles bind their identity to the original registration. A stale handle cannot regain ownership after reconnecting or reusing a name.

The broker setup guide includes worker startup commands and a runnable SDK client. [Broker setup](../../04-guides/03-message-broker/01-run-the-message-broker.md#connect-a-code-worker)
