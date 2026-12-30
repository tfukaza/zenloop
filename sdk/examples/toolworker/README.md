# SDK application and tool worker

This example runs exactly two containers: an SDK application and a persistent
worker. The application uses a scripted model that checks each tool result; no
provider account or API key is required. It writes a file, appends through shell,
reads it back, and checks that application secrets are absent from the worker.

From the repository root, run the complete acceptance check:

```sh
python3 sdk/examples/toolworker/toolworker_demo.py
```

The script generates short-lived certificates in a private temporary directory,
builds both images, runs Compose, inspects deployed grants and the resulting file,
and removes the containers, network, and workspace volume even after failure.
Docker Engine/Desktop and Docker Compose must be running. A missing runtime fails
the check rather than silently skipping it.

To run Compose manually:

```sh
go run ./sdk/examples/toolworker/cmd/devcert -out sdk/examples/toolworker/.local/certs
docker compose -f sdk/examples/toolworker/compose.yaml up --build \
  --abort-on-container-exit --exit-code-from zenloop
docker compose -f sdk/examples/toolworker/compose.yaml down --volumes --remove-orphans
```

Certificates expire after 24 hours. Remove the development certificate directory
and regenerate it when necessary. The CA signing key stays on the host. Leaf keys
are readable by their nonroot service through individually granted mounts; the
host certificate directory has owner-only access. These certificates are for local
development, not a production certificate issuance system.

## Selecting tool placement

Both binaries import the same built-in implementations. The application chooses
placement when configuring an agent:

```go
tools := []tool.Tool{filetools.ReadFile{}, filetools.WriteFile{}, shell.Shell{}}

// Direct execution in the application's environment.
direct := &sdk.Agent{Tools: tools}

// Remote execution using the worker's instances and environment.
worker, err := toolworker.Dial(ctx, toolworker.ClientConfig{
    Endpoint: "tool-worker:8443",
    TLS: clientTLS,
    Tools: tools,
})
if err != nil { return err }
defer worker.Close(cleanupCtx)
isolated := &sdk.Agent{Tools: worker.Tools()}
```

`Dial` authenticates, checks contracts, and opens one logical worker session. The
supplied local implementations are never executed by the proxies. Captured Go
values and dependencies are not transported; construct worker instances separately.
Application-side descriptions and scheduling remain local. Worker execution uses
worker-owned contexts, filesystem handles, and invocation IDs.

The example uses a scripted model so its assertions run deterministically. A real
application can use the normal provider `ClientConfig`, `model.ClientSet`, and typed
model selection APIs in the application binary. Supply provider credentials only
to that service and set the resulting model and client set on its `sdk.Agent`.
No provider endpoint, credential, or model configuration belongs in the worker.

## Discovery and authentication

Compose DNS answers **where**: `tool-worker` resolves to the service container.
The application uses its internal port 8443; no host port is published.

Mutual TLS answers **who**. The application trusts the development CA and verifies
DNS name `tool-worker`. The worker verifies a client-authentication certificate
and allows URI identity `spiffe://zenloop.local/app`. The URI is an identifier in
our example certificates; this example does not deploy SPIFFE infrastructure.
The worker certificate has only server-authentication usage and cannot authorize
application-client requests.

Authorization answers **what**: a session belongs to the verified application and
allows only its configured tool contracts. Private network access alone grants
nothing. Both services join the internal control network; only the application
also joins the model-egress network. Compose starts services, while authenticated
gRPC health checks establish readiness.

## Lifetime and failure behavior

The client owns one worker session and its connection. Share its handles with
child agents explicitly when they should use the same workspace. Only one session
is active per worker. Closing it releases logical resources; workspace files
remain until the volume is removed. A logical session is not a tenant sandbox.
The entire container is the containment boundary, and tools can access their own
worker environment, including its server identity.

Transport reconnection does not replay executions. An uncertain failure carries
an execution ID that can be inspected with `worker.Execution(ctx, id)` while the
worker retains its session. Reusing an accepted execution ID never reruns a tool.
A new model-requested call is a separate operation; an application must decide how
to reconcile uncertain mutations. No result recovery or durable execution journal
is supplied. Worker restart loses session/execution state, even if files persist.

After an application crash or an uncertain session allocation during `Dial`,
restart the worker to reclaim an abandoned session. There is no automatic lease
or orphan reclamation. Cancellation stops cooperative handlers and owned shell
process groups; Compose teardown stops the container. A shell that deliberately
escapes its process group is not a separate containment boundary.

Managed Docker/Podman launchers, fresh workers per invocation, Python bridging,
streamed tool output, and VM provisioning are separate milestones.

## Protocol development

Generated protocol sources are checked in. With protoc 29.3 on PATH, run
`sh sdk/toolworker/generate-worker-protocol.sh` to regenerate, or add `-check` to verify
freshness without modifying files. The script pins both Go generator versions;
CI verifies the compiler download checksum and generated sources. Tool authors
write ordinary Go tools and do not need to define Protobuf messages per tool.

For the three isolation tiers and optional OpenShell placement, see the
[advanced deployment guide](../../../docs/public/adk/04-guides/02-deploy-an-adk-tool-worker.md).
