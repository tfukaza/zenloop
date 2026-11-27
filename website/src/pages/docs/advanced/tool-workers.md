---
layout: ../../../layouts/Docs.astro
title: "Container deployment and tool isolation"
---

# Container deployment and tool isolation


Choose direct, container, or VM/dedicated-machine tool execution. Run the two-container Compose example, keep model credentials in the application, and understand the proposed OpenShell worker deployment.

## Detailed contract and examples

## Container deployment and tool isolation

Use a tool worker to keep the agent loop and model credentials outside the
environment where tools execute. Think of a laboratory glove box: the agent acts
through tools inside the box, whose filesystem, network, and resource grants
limit what those actions can affect.

The application can itself run in a container. Keep it separate from the worker:
putting the application and shell tools together in one container does not isolate
those tools from the application's environment or credentials.

## Choose an isolation tier

| Tier | Placement | Boundary and current support |
| --- | --- | --- |
| Direct | Agent and tools run in the application process | No separation from application permissions or credentials; supported without a worker |
| Container | Agent runs in the application; tools run in a sibling worker container | Separate filesystem, environment, and resource grants with a shared kernel; demonstrated by the Compose example |
| VM or dedicated machine | Agent runs in the application; tools run on a separate VM or physical worker | Stronger separation from application memory and storage; the protocol can reach an externally deployed worker, but Zenloop does not provision it |

In the latter two tiers, tool execution receives a worker-owned `tool.Context`.
The agent's context, provider clients, and LLM credentials are not serialized into
it. Actual protection depends on runtime configuration, mounts, network access,
and exposed services; none of these tiers promises complete isolation.

```text
Application (host process or application container)
  Agent loop / sessions / model clients / LLM credentials
                         |
                 Authenticated tool RPC
                         |
Container, VM, or dedicated machine
  Tool worker / worker-owned context / workspace / shell
```

## Run the two-container example

The [Compose example](https://github.com/tfukaza/zenloop/blob/main/examples/toolworker/README.md) builds two separate Go
binaries and container images: an SDK application and a persistent tool worker.
Both import the shared tool implementations. Compose supervises sibling containers;
neither runs Docker inside itself or receives the Docker socket.

From the repository root, with Docker Engine/Desktop and Compose running:

```sh
python3 scripts/toolworker_demo.py
```

This acceptance script generates temporary development certificates, builds and
runs both services, verifies remote file and shell operations, checks deployed
resource grants and credential separation, and cleans up its containers, networks,
and workspace volume. No provider account or paid model is needed: the application
uses a deterministic model that checks every tool result. Success prints JSON
with `status: "ok"`, `services: 2`, and a successful application report.

For manual operation, run:

```sh
go run ./examples/toolworker/cmd/devcert -out examples/toolworker/.local/certs
docker compose -f examples/toolworker/compose.yaml up --build \
  --abort-on-container-exit --exit-code-from zenloop
docker compose -f examples/toolworker/compose.yaml down --volumes --remove-orphans
```

The certificate generator refuses to overwrite existing files. Certificates expire
after 24 hours; remove only this example's generated certificate directory before
regenerating. Manual teardown deletes the workspace volume; omit `--volumes` if
you intend to preserve it. Development certificates are not a production issuance
or rotation system.

The services receive these resources:

| Resource | Application | Tool worker |
| --- | --- | --- |
| TLS material | Public CA and application leaf certificate/key | Public CA and worker leaf certificate/key |
| Networks | Internal tool network and model-egress network | Internal tool network only |
| Writable workspace | None | Dedicated workspace volume |
| Provider credentials | Configure here when replacing the scripted model | None |

Both services run as nonroot with read-only root filesystems, dropped capabilities,
no-new-privileges, and CPU, memory, and process limits. No host ports or application
directory mounts are exposed. The CA signing key stays on the host. The worker can
read its own environment and server identity; grant it no application client keys
or broader credentials.

For a real model, configure normal provider clients and typed model selection in
the application binary. Pass provider credentials only to that service. Keep every
agent-visible filesystem and shell capability on the worker when it must operate
inside this boundary; a directly registered host tool retains host permissions.

## Define once, select placement when registering

Tools use ordinary typed Go `Run` methods and the existing generator. Name and
description metadata use Go constants. Input/output schemas derive from Go types;
`ConfigureDefinition` supplies explicit Go schema overrides. There are no custom
Zenloop comment directives or remote eligibility annotations.

```go
tools := []tool.Tool{builtin.ReadFile{}, builtin.WriteFile{}, builtin.Shell{}}
direct := &sdk.Agent{Tools: tools}

worker, err := toolworker.Dial(ctx, toolworker.ClientConfig{
    Endpoint: "tool-worker:8443",
    TLS: clientTLS,
    Tools: tools,
})
if err != nil { return err }
defer func() {
    cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
    defer cancel()
    // Handle or report a cleanup error in your application.
    _ = worker.Close(cleanup)
}()
isolated := &sdk.Agent{Tools: worker.Tools()}
```

`Dial` verifies readiness, authenticates, compares contracts, and opens one logical
session. Its context bounds startup; the client owns the subsequent lifetime.
`Tools()` returns an owned slice of remote `tool.Tool` proxies. The supplied local
implementations are never executed by those proxies. Application-side dynamic
descriptions and scheduling remain application-side.

The worker executable registers separate instances of the same tool implementations:

```go
server, err := toolworker.NewServer(toolworker.ServerConfig{
    TLS: serverTLS,
    AllowedClients: []string{"spiffe://zenloop.local/app"},
    Workspace: "/workspace",
    Tools: []tool.Tool{builtin.ReadFile{}, builtin.WriteFile{}, builtin.Shell{}},
})
if err != nil { return err }
return server.Serve(ctx, listener)
```

Build separate application and worker binaries. Each constructs its own dependencies;
closures, configuration values, and Go object references are not transported. The
worker creates `tool.Context` with its filesystem, cancellation, and local IDs.
It receives no host agent object, work controller, model clients, or credentials.
Code that needs dependencies must obtain them from its deployment environment.
Agent orchestration and explicitly credentialed host capabilities stay trusted.

## Discovery, identity, and authorization

Compose DNS locates `tool-worker:8443`. Mutual TLS proves service identities; the
application verifies the worker hostname and the worker verifies an allowed client
certificate URI. Session ownership and tool grants authorize individual operations.
A private network alone is not authentication.

The example generates development certificates on the host. It mounts separate
leaf keys per service and only the public CA certificate into both. The CA signing
key stays outside both containers. Client and server leaf certificates have distinct
extended key usages. Worker credentials do not authorize application-client RPCs.
Production certificate issuance and rotation belong to deployment infrastructure.

Both containers join an internal control network; only the application also joins
the model-egress network. No worker host port, Docker socket, provider credentials,
or application-directory mount is exposed. The worker still has access to its own
container resources and server identity. Containment limits damage to granted
resources; it does not prove safety against escapes or misconfigured grants.

## VM and dedicated-machine workers

Deploy the worker binary and its dependencies on the chosen machine, provision
its workspace and TLS identity there, and configure the application with its
reachable endpoint. The `toolworker.Dial` and `worker.Tools()` APIs stay the same.
The client must trust the issuing CA and verify the worker's certificate name;
the server must authorize the application's client identity. Open only the
required authenticated service path and keep application storage and credentials
outside worker access. VM creation, physical-machine deployment, certificate
rotation, and infrastructure teardown belong to your deployment system.

## Optional OpenShell deployment

OpenShell can supply the runtime management and policy layer around a tool worker.
Its gateway provisions workloads; a trusted supervisor outside the workload
boundary mediates network access and applies policy. Our proposed worker-only
placement keeps the Zenloop application outside the OpenShell sandbox and runs
only the tool worker inside it. See NVIDIA's versioned
[architecture](https://docs.nvidia.com/openshell/v0.1.8/about/architecture).

OpenShell's Docker and Podman drivers fit the container tier. Its MicroVM driver
fits VM placement and uses Apple Hypervisor on macOS or KVM on Linux. This is not
a claim of Firecracker integration. Host-directory sharing can weaken the VM
boundary; review the documented mount limitations before granting it. See
[runtimes](https://docs.nvidia.com/openshell/v0.1.8/how-it-works/sandboxes/runtimes).

```text
Trusted application -- tool RPC through tunnel --> OpenShell sandbox
                                                    Tool worker
OpenShell gateway + trusted supervisor
  Provisioning / policy / network mediation / optional credential injection
```

This differs from Compose networking: OpenShell's Docker workload has ordinary
networking disabled. Its supported port forwarding is a candidate path to the
worker's loopback service. Keep end-to-end mutual TLS, verifying the worker's
certificate name even when dialing a local tunnel endpoint. See
[port forwarding](https://docs.nvidia.com/openshell/v0.1.8/how-it-works/sandboxes/overview#port-forwarding).
The application API would remain:

```go
// Proposed deployment excerpt: provision the worker and tunnel separately.
// clientTLS verifies the worker identity, not the tunnel's loopback address.
worker, err := toolworker.Dial(ctx, toolworker.ClientConfig{
    Endpoint: "127.0.0.1:8443",
    TLS: clientTLS,
    Tools: tools,
})
if err != nil { return err }
// Register worker.Tools() and close the client as in the example above.
```

For worker tools that need an external API, OpenShell can expose credential
placeholders and insert real credentials into approved requests. LLM credentials
can remain solely in the application. A placeholder still grants access to the
permitted operations; it does not prevent misuse of that authority. See
[providers](https://docs.nvidia.com/openshell/v0.1.8/how-it-works/providers/overview).

The worker-only OpenShell topology is **not yet qualified**. Before publishing a
runnable recipe, verify image/runtime compatibility, workspace and identity
provisioning, gRPC through the tunnel, mutual TLS, cancellation, tunnel failures,
restart semantics, and owned-resource cleanup. OpenShell adds gateway/supervisor
infrastructure beyond the two Compose services.

The existing [OpenShell recipe](https://github.com/tfukaza/zenloop/blob/main/docs/deployment-openshell.md) is a separate, version-pinned
v0.1.6 deployment that runs the whole application inside OpenShell with credential
substitution. Its recorded test results do not qualify this new topology or
v0.1.8. Keep that recipe's pinned versions until a separately tested upgrade.

## Contracts and wire behavior

Protobuf defines the envelope, not each tool. Generated gRPC client/server plumbing
provides four unary RPCs: `OpenSession`, `Execute`, `GetExecution`, `CloseSession`.
Standard authenticated gRPC health checks establish readiness. No proto is authored
per application tool.

On open, compare protocol version and deterministic SHA-256 fingerprints of names,
input/output schemas, and foreground requirements. Map key order is canonicalized
by JSON encoding; schemas match exactly rather than inferring compatibility. Tool
prose and dynamic callbacks are excluded. Only requested tools are granted.
Fingerprints detect contract mismatches; they do not authenticate implementations.

Worker registration validates schemas. The worker validates incoming arguments;
the application independently validates returned JSON against its expected schema.
Valid partial results survive tool errors, including errors with an empty message.
A `*toolworker.ToolError` identifies an implementation error. Transport failures
return `*toolworker.InvocationError` with execution ID and outcome uncertainty.

Defaults are four concurrent executions, 4096 accepted execution IDs per session,
1 MiB each for arguments/results, and two minutes per execution. `Limits` allows
changing concurrency, accepted-call count, and timeout. Rejected calls do not consume
accepted execution slots. Limits are separate from JSON Schema validation.

## Ownership, cancellation, and failure

One active logical session is supported per worker. Share its handles explicitly
when root and child agents should use the same workspace. A container is one
security boundary; logical sessions do not isolate hostile tenants.

Each accepted execution ID is recorded until session closure. Reusing it never
runs the tool again. Transport reconnection does not replay operations or reopen
sessions. `worker.Execution(ctx, id)` inspects retained status; it does not recover
result data. Unknown status after restart cannot prove an operation did not happen.
An oversized result may also follow a completed mutation; reconcile uncertain
outcomes instead of automatically retrying with a new ID.

Cancellation reaches cooperative handlers and owned shell process groups.
`Close(ctx)` starts cancellation once and bounds the caller's wait; cleanup remains
owned after a wait timeout. A new session is not admitted while old handlers remain
active. Arbitrary Go handlers cannot be forcibly terminated in-process, and detached
shell daemons can escape process-group cleanup. Container teardown supplies the
outer cleanup boundary.

Closing a logical session does not destroy externally supervised infrastructure
or erase workspace files. An application crash or uncertain session allocation
during `Dial` may leave a session allocated; restart the worker to reclaim it.
No automatic lease, orphan reclamation, durable journal, or state recovery is provided.

## Later milestones

The same remote protocol can reach externally deployed VM or physical-machine
workers; this does not provision those machines. Direct execution needs no worker.
Managed Docker/Podman launchers, fresh workers per invocation, persistent Python
interpreters and worker-local `tools.call`, streamed output, and managed microVMs
are deferred. Nix concerns image/build reproducibility; Firecracker uses KVM.
The existing attached-stream command sandbox remains supported separately.

See the [test design](https://github.com/tfukaza/zenloop/blob/main/docs/tool-worker-test-design.md),
[isolation architecture](https://github.com/tfukaza/zenloop/blob/main/docs/isolation-architecture.md), and
[current command sandbox](/docs/harness/sandbox/).


## API reference

[Exported types, fields, functions, and methods](/docs/reference/sdk/toolworker/).


## Continue reading

- [Deterministic agent teams](/docs/advanced/orchestration/)
- [Provider clients and authentication](/docs/advanced/authentication/)
- [Tracing and telemetry](/docs/advanced/tracing/)
