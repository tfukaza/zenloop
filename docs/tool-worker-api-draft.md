# Tool workers: API and deployment draft

Status: architecture agreed November 15, 2026; implementation API names remain
illustrative. gRPC with Protobuf is the selected worker protocol. Managed runtime
launch scope remains proposed below; this document is not a current support claim.

## Final architecture

The mental model is a laboratory glove box: the trusted application operates
through tools into a contained execution environment. Containment limits damage
to granted capabilities; it is not an unconditional guarantee against escapes or
misconfigured grants.

- Three placements: direct application execution, container workers, and workers
  on VMs or dedicated machines. The agent loop and LLM credentials remain outside
  isolated tool environments.
- Two separate binaries, importing shared tool packages: application and worker.
- One gRPC/Protobuf service contract across isolated placements, with generated
  client/server plumbing and existing libraries for authentication, connection
  management, health checks, observability, streaming, deadlines, and cancellation.
- Restricted private networking and service discovery where available; TLS/mTLS
  establishes service identity. Private network membership alone is not trust.
- Generated per-tool contracts plus startup compatibility and runtime validation.
- Worker-created tool contexts, workspace access, and subprocess environments;
  host clients and credentials never cross the protocol boundary.
- Fresh per-invocation execution or persistent session execution. Explicit
  session-to-worker routing preserves state; arbitrary load balancing must not
  move calls to another worker without an explicit recovery mechanism.
- Infrastructure lifecycle remains separate from tool invocation. Automatic
  transport reconnection never implies automatic replay of mutating operations.


## Agreed direction

Keep the agent loop, model clients, and LLM credentials in the trusted application.
Tools can execute directly or in a separate worker. Use separate application and
worker entry points and binaries; do not support an application/worker mode switch
as the documented packaging pattern. Both binaries can import shared tool packages.
Go closures, pointers, and live dependencies do not transfer between processes.

| Placement | Tool execution | Context owner |
| --- | --- | --- |
| Direct | Application process | Application runtime |
| Container | Worker binary in a hardened container | Container worker |
| Isolated worker | Worker binary in a VM or on a dedicated physical machine | Remote worker |

VMs and dedicated machines provide stronger separation, not an unconditional
promise of complete isolation. Shared mounts, network services, management APIs,
and exported artifacts remain part of the security boundary.

Workers support two execution lifetimes: fresh per invocation and persistent per
session. Persistent containers do not inherently provide persistent Python
interpreters. Interpreter state must be an explicit capability. Workspace
persistence is a separate policy; fresh workers can still share writable files.
Worker sharing between root and child sessions must be explicit, not accidental.

## Packaging and deployment

```text
myapp/
  tools/                  shared tool implementations and generated contract
  cmd/agent/main.go       application entry point
  cmd/tool-worker/main.go worker entry point
```

Build each entry point separately. For example, for an ARM Linux worker with
CGO-independent dependencies:

```sh
go build -o bin/agent ./cmd/agent
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 \
  go build -o bin/tool-worker ./cmd/tool-worker
```

Choose GOARCH for the worker's deployment target. A macOS executable cannot run
in a Linux container. Install runtime dependencies such as Python in the image.
Only the worker executable and its required dependencies belong in that image;
never embed credentials in either binary or image.

For direct execution, deploy only the application. For containers, build both
artifacts and a worker image, then run the application. The application uses a
trusted launcher to start and clean up worker containers automatically; developers
need not manually start a second service. The worker receives neither the Docker
socket nor arbitrary control over launch flags or host mounts.

For a VM or physical machine, deploy and supervise the worker service separately,
then configure the application with its authenticated endpoint. The application
creates and closes logical worker sessions. Closing a session does not destroy
externally managed infrastructure. VM provisioning is outside the tool-call API.

## Worker-owned execution context

In both isolated placements, the worker constructs tool.Context locally. It does
not deserialize the host context. Its filesystem points to the worker workspace;
its subprocess environment is explicitly configured locally. Only permitted
metadata, call identifiers, deadlines, cancellation, and arguments cross the wire.
Model clients, credential resolvers, host filesystem handles, and arbitrary agent
objects do not cross it. The current broad tool.Context requires an API review to
make this separation enforceable and clear.

Every file read, search, edit, shell, and Python operation must use this boundary.
Host callbacks are separately granted host capabilities, not isolated tools.
Python tools.call should dispatch to the worker-local registry by default.
Credentialed host bridges require explicit grants and independent authorization.

## Backend research: communication and contracts

Container boundaries do not prescribe a new application protocol. Docker exposes
network interfaces; services can use normal service APIs. Local processes can
instead communicate through private streams or Unix sockets. These choices are
independent of the schema and generated-client strategy.

| Approach | Contract | Transport | Assessment |
| --- | --- | --- | --- |
| gRPC + Protobuf | IDL generates client/server types; numbered fields support defined evolution rules | HTTP/2, normally TLS remotely | Strong service tooling, streaming, deadlines; tool JSON still needs its own schema checks |
| HTTP + OpenAPI | API description can drive client/server generation and validation tooling | HTTP; HTTPS remotely; local Unix-socket HTTP is possible | Familiar deployment and diagnostics; generation alone does not enforce validation |
| Existing Zenloop worker protocol | Generated tool schemas and bounded framed JSON | Attached stdin/stdout | Reuses current network-disabled container design; session multiplexing/versioning must be added |

Protobuf decoding does not enforce business constraints such as a nonempty path.
Likewise, a generic gRPC Call(name, json_arguments) request only types its envelope;
it cannot compile-time-check each tool's arbitrary JSON payload. Keep existing
Go tool generation and JSON Schema validation regardless of the envelope protocol.
OpenAPI describes contracts; enforcement requires actual validators. No transport
or schema fingerprint authenticates the worker or proves implementation behavior.

### Selected transport: gRPC with Protobuf

Treat application and worker as separate services, using gRPC for both local
containers and remote machines. Use generated service clients/servers, TLS/mTLS,
and existing authentication, health, observability, deadline, cancellation, and
connection-management facilities. Retire attached streams as the proposed new
worker transport; the existing command sandbox continues using them until cutover.

Protobuf describes the worker session/call/event envelope. Existing generated tool
schemas describe individual tools; developers do not author a proto per tool.
Connection reconnection does not resume execution or make retries safe. Specify
execution IDs, status lookup, duplicate-call handling, and retry rules explicitly;
never automatically repeat a potentially mutating tool after an ambiguous failure.
Cancellation signals also require cooperative handlers and process termination.

Local launchers must provide a reachable, restricted control endpoint without
granting arbitrary outbound networking. The current network=none implementation
cannot simply be retained with TCP gRPC; endpoint routing, egress denial, and
bootstrap identities require an explicit design and validation. Remote workers
use authenticated TLS endpoints. Worker identities are distinct from LLM keys and
must not be inherited by generated subprocesses. Compromise of an entire worker
machine must not grant application authority.

Illustrative service shape, not final execution semantics:

```protobuf
service ToolWorker {
  rpc OpenSession(OpenSessionRequest) returns (OpenSessionResponse);
  rpc DescribeTools(DescribeToolsRequest) returns (DescribeToolsResponse);
  rpc Execute(ExecuteRequest) returns (stream ExecuteEvent);
  rpc CloseSession(CloseSessionRequest) returns (CloseSessionResponse);
}
```

### Proposed day-one runtime scope

Keep execution placement, infrastructure launchers, and image construction distinct.
This matrix is a recommendation pending agreement, not current support.

| Component | Proposed role |
| --- | --- |
| Direct | Existing in-process tools, no worker required |
| Docker | First-class managed container launcher |
| Podman | First-class managed container launcher with independent isolation tests |
| Nix | Optional reproducible worker/image build tooling, not an isolation backend |
| VM or dedicated machine | Connect to an externally provisioned worker over gRPC |
| Firecracker on KVM | Candidate managed microVM launcher; requires a separate Linux-specific implementation and validation |

Firecracker uses KVM; these are not two competing runtime adapters. Generic KVM
management would require a VMM such as QEMU plus a provisioning/lifecycle layer.
Do not claim managed VM support merely because the worker can connect to a VM.
Firecracker requires Linux and usable KVM access; it is not a native macOS launcher.
Podman on macOS likewise requires a managed Linux VM. Docker/Podman compatibility
must cover mounts, user mapping, cgroups/resource limits, endpoint reachability,
egress denial, cancellation, and orphan recovery; CLI similarity is insufficient.
Nix build sandboxing does not define the long-lived untrusted worker boundary.

## Contract and validation

Extend the existing tool generator to produce worker registration, a contract
manifest, and typed remote handles from the same tool definitions. Each tool
contract contains name, parameter schema, output schema, and execution-relevant
metadata. Dynamic descriptions are separate from the structural fingerprint.

On binding, check protocol compatibility and exact structural agreement for each
bound tool. Extra unbound tools do not automatically become agent capabilities.
Initially reject structural differences rather than infer schema compatibility.
Define canonicalization so the fingerprint is deterministic; never hash incidental
map ordering. Compatible schema evolution can be considered later.

Validate arguments at the worker and results at the application. Worker-side
output validation provides earlier diagnostics but is not a substitute for host
validation. Bound output sizes and concurrency independently of schema validity.
Validate deadlines and metadata as untrusted inputs. Typed generated clients help
application callers; model-generated arguments still require runtime validation.

## Illustrative API

Shared tools include ReadFile, Search, and RunPython. The worker executable
registers their implementations:

```go
func main() {
    toolworker.Main(toolworker.Config{
        Tools: []tool.Tool{
            tools.ReadFile{},
            tools.Search{},
            tools.RunPython{},
        },
    })
}
```

Direct application registration uses those implementations unchanged:

```go
agent := sdk.Agent{
    Clients: clients,
    Model: selectedModel,
    Tools: []tool.Tool{tools.ReadFile{}, tools.Search{}, tools.RunPython{}},
}
```

Container execution binds generated remote handles:

```go
worker, err := toolworker.Open(ctx, toolworker.Config{
    Backend: dockerBackend,
    Lifetime: toolworker.PerSession, // Or PerInvocation.
    Workspace: workspace,
})
if err != nil { return err }
defer worker.Close(cleanupCtx)

remote, err := tools.Connect(ctx, worker) // Checks generated contracts.
if err != nil { return err }
agent := sdk.Agent{
    Clients: clients,
    Model: selectedModel,
    Tools: []tool.Tool{remote.ReadFile(), remote.Search(), remote.RunPython()},
}
```

For per-invocation execution, startup binding must obtain a trusted contract
without retaining an execution worker; every subsequently launched worker must
match it. The mechanism (manifest packaged with the image or a discovery worker)
remains to be selected. Open returns a logical handle, not necessarily one live
container. Remote service connection uses a separate Dial configuration with an
endpoint and identity; the same generated Connect binding then applies.

## Remaining design work

- Finalize lifecycle interfaces and the gRPC service, including the distinction between
  a host workspace path and a provisioned remote workspace identifier.
- Define the worker-local tool context and dependency construction contract.
- Define protocol negotiation, canonical contract manifests, errors, cancellation,
  bounded streaming, concurrency, and partial results.
- Define root/subagent worker ownership, explicit sharing, idle expiry, and cleanup.
- Report state loss on worker failure; do not silently recreate persistent state.
- Protect the control channel from generated children and enforce session/tool
  authorization independently of what the model requests.
- Keep agent-management operations in the trusted runtime; do not blindly move
  orchestration tools or host authorization into an execution worker.

## Research sources

Reviewed November 15, 2026:

- [Docker networking](https://docs.docker.com/engine/network/): ordinary network
  connectivity across container boundaries; network access is enabled by default.
- [gRPC core concepts](https://grpc.io/docs/what-is-grpc/core-concepts/): service
  definitions, generated stubs, RPC lifecycle, streaming, deadlines, cancellation.
- [Protobuf language guide](https://protobuf.dev/programming-guides/proto3/):
  generated types and wire-compatible/unsafe schema evolution.
- [OpenAPI specification](https://spec.openapis.org/oas/latest.html):
  language-independent HTTP API descriptions and schema contracts.
- [MCP transports](https://modelcontextprotocol.io/specification/2025-06-18/basic/transports):
  JSON-RPC over stdio and Streamable HTTP as another established tool-service pattern.

See [isolation architecture](isolation-architecture.md) and the
[current command isolation contract](sandbox-execution.md).

Additional runtime references reviewed November 15, 2026:

- [Podman documentation](https://podman.io/docs).
- [Nix sandbox configuration](https://nix.dev/manual/nix/stable/command-ref/conf-file.html#conf-sandbox).
- [Firecracker architecture](https://firecracker-microvm.github.io/).
- [Firecracker prerequisites](https://github.com/firecracker-microvm/firecracker/blob/main/docs/getting-started.md).

- [Docker Compose networking](https://docs.docker.com/compose/how-tos/networking/): private service-name discovery.
- [Kubernetes Services](https://kubernetes.io/docs/concepts/services-networking/service/): stable service endpoints; stateful worker routing remains an application concern.
