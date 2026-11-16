# Tiered agent and tool isolation

Status: proposed direction, updated November 15, 2026. These are deployment
presets to design toward, not implemented security guarantees. The names below
describe isolation boundaries; they do not renumber the existing deployment demos.

## Deployment tiers

Define tiers by what remains protected when an execution environment is
compromised. Container placement alone does not establish the strength of the
boundary.

| Preset | Placement | Intended protection |
| --- | --- | --- |
| Direct | Agent and tools in application process | No tool execution isolation |
| Container | Agent in application; tools in hardened worker containers | Restricts tool filesystem, network, and resource access |
| Isolated worker | Agent in application; tools in a separate VM or dedicated physical machine | Separates tool execution from application memory and storage |

The [tool-worker API draft](tool-worker-api-draft.md) records separate binary
packaging, per-invocation and persistent session lifetimes, worker-owned tool
contexts, deployment, contracts, and transport research. In both isolated tiers,
the worker constructs its own execution context; host clients and credentials are
not serialized into it. These replace the earlier three placement presets.

Sibling containers avoid needing nested containers. A trusted manager controls
their lifecycle; generated code never receives the Docker socket or equivalent
management authority. Ordinary containers share a kernel, so the hosted
arbitrary-code threat model should consider a stronger runtime such as gVisor or
microVMs and execution workers separate from the credential-bearing application.
VM isolation still depends on configuration, shared resources, and exposed APIs.

## Isolated-worker boundary

```text
Trusted application
  Agent loop / sessions / model clients / LLM credentials
  Session authorization / worker manager
                 |
       Scoped tool protocol
                 |
Container, VM, or dedicated machine
  Tool worker / local tool.Context
  Workspace / shell / Python / custom tool implementations
```

The agent remains outside the tool execution boundary. Keep LLM keys and broad
application credentials outside it. Independently authorize operations even when
the agent loop runs in the application. Treat worker results as untrusted data.
A VM or dedicated machine strengthens separation but is not a promise of complete
isolation; shared resources and management interfaces remain relevant.

Moving the agent itself into a separate deployment remains a possible future
architecture, not one of these three tool-execution tiers.

## Shared requirements

- The manager exposes session-scoped lifecycle operations. Trusted policy selects
  images, mounts, limits, and network access; model output cannot supply arbitrary
  runtime flags or host paths.
- All agent-visible file operations use the same workspace policy, including
  reads, searches, writes, shell commands, and code execution. Host-side tools
  must not silently bypass that policy.
- Prefer a dedicated workspace volume or checkout for hosted sessions, with
  explicit export of changes. A writable host repository grants authority to
  change or destroy its files and plant code that may execute later outside the
  sandbox. Exported artifacts remain untrusted.
- Decide whether storage and execution isolation are per invocation, session, or
  tenant. Fresh containers sharing a writable workspace retain shared state.
- Resource limits, deadlines, descendant cancellation, cleanup, and orphan
  recovery belong to the execution service. Bound persistent storage as well as
  CPU, memory, processes, and output.
- No direct network access does not mean no mediated access. Credentialed host
  tools and gateways enforce their own operation and data-disclosure policy.
- VM boundaries do not prevent prompt injection or misuse of authorized tools.
  Keep authorization outside the model.

## Zenloop integration

Treat execution placement and agent placement as separate configuration choices,
then offer the tiers as deployment presets.

The existing `sdk/tool/sandbox.Backend` launches individual isolated runners. Its
local Docker implementation uses fresh containers, no network, non-root execution,
a read-only root filesystem, dropped capabilities, and resource limits. Exposed
Go tools still execute with application permissions. This is script isolation,
not whole-agent isolation; see [the current contract](sandbox-execution.md).

A remote execution backend can preserve the executor abstraction, but needs
explicit workspace provisioning and ownership semantics rather than assuming a
local pathname identifies remote storage. Moving the agent requires a separate
session-worker or launcher contract, including authenticated communication,
session lifecycle, and recovery. Do not hide that distinction inside the tool
backend API.

This direction complements the [credential proxy plan](credential-proxy-plan.md)
and [security roadmap](security-todo.md). Garden remains messaging and
coordination; credential handling belongs to the external gateway or broker.

## References

- [Docker Engine security](https://docs.docker.com/engine/security/): daemon authority and container isolation limitations.
- [gVisor architecture](https://github.com/google/gvisor/blob/master/g3doc/architecture_guide/intro_to_gvisor.md): an additional kernel isolation boundary for container workloads.
