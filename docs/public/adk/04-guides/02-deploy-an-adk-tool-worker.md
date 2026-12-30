---
slug: sdk/worker-deployment
api: sdk/toolworker
---

# Deploy an ADK tool worker

Run the application and an authenticated `sdk/toolworker` service in separate processes. Use Docker Compose for the local example. At the end, the application receives a tool result from its worker. The same Go setup can run across separate machines. See [tool call workers](../03-reference/03-runtime/12-worker-execution.md) for the
protocol, lifecycle, and MCP placement.

## Run the two-container example

The [Compose example](../../../../sdk/examples/toolworker/README.md) builds two separate Go
binaries and container images: an SDK application and a persistent tool worker.
Both import the shared tool implementations. Compose supervises sibling containers;
neither runs Docker inside itself or receives the Docker socket.

From the repository root, with Docker Engine/Desktop and Compose running:

```sh
python3 sdk/examples/toolworker/toolworker_demo.py
```

This acceptance script generates temporary development certificates, builds and
runs both services, verifies remote file and shell operations, checks deployed
resource grants and credential separation, and cleans up its containers, networks,
and workspace volume. No provider account or paid model is needed: the application
uses a deterministic model that checks every tool result. Success prints JSON
with `status: "ok"`, `services: 2`, and a successful application report.

For manual operation, run:

```sh
go run ./sdk/examples/toolworker/cmd/devcert -out sdk/examples/toolworker/.local/certs
docker compose -f sdk/examples/toolworker/compose.yaml up --build \
  --abort-on-container-exit --exit-code-from zenloop
docker compose -f sdk/examples/toolworker/compose.yaml down --volumes --remove-orphans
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
ZenLoop comment directives or remote eligibility annotations.

```go
tools := []tool.Tool{filetools.ReadFile{}, filetools.WriteFile{}, shell.Shell{}}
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
    Tools: []tool.Tool{filetools.ReadFile{}, filetools.WriteFile{}, shell.Shell{}},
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

## Deployment identity and authorization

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
placement keeps the ZenLoop application outside the OpenShell sandbox and runs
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

The existing [OpenShell recipe](../../../examples/deployment/openshell/README.md) is a separate, version-pinned
v0.1.6 deployment that runs the whole application inside OpenShell with credential
substitution. Its recorded test results do not qualify this new topology or
v0.1.8. Keep that recipe's pinned versions until a separately tested upgrade.
