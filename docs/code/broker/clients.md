# Broker clients

Construct one remote broker per process and share it across that process's sessions. Unix sockets support private same-user operation; authenticated TLS requires immutable certificates, client authorities, and exact allowed URI SAN identities. Closing a client releases its registrations without stopping the shared service. Do not assume a stale handle regains ownership after a reconnect or reused name.

See the [SDK client setup](../broker.md#run-the-sdk-client-example) before running the example.

See the [instructions for joining a Code backend](../broker.md#join-a-code-backend).
