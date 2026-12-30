---
slug: advanced/tool-workers
api: sdk/toolworker
label: Worker execution
---

# Tool call workers

A tool call worker executes selected tools outside the agent process. The
application owns the conversation, model requests, scheduling, and per-agent
tool policy. It registers ordinary tools for local execution or tool proxies
that send calls to a worker. Moving one tool to a worker changes where that tool
runs. Every tool still registered locally keeps the application's permissions.

## Worker interfaces

| Interface or option | Behavior |
| --- | --- |
| `sdk/toolworker` | Provides the server and host proxy for remote tool calls. |
| `--tool-container IMAGE` | Runs selected Code tools in a managed tool worker container. |
| Local tools | Run in the application with its permissions. |
| Proxied tools | Run on the configured worker. The host still controls scheduling and policy. |

## Where MCP runs

| Setup | MCP client | MCP server |
| --- | --- | --- |
| ZenLoop Code with `--tool-container` | Inside the managed tool container | Stdio child of the worker, in that same container |
| ZenLoop Code with a gateway-backed connector | On the host over attached stdio | In a separate connector container with a private path to its gateway |
| ZenLoop Code with host tools | In the host process | Stdio child of the host process, or an external HTTP service |
| ADK with a self-managed `sdk/toolworker` | Wherever your Go application calls `mcp.Connect` | Stdio child of that process, or an external HTTP service |

For the ADK setup, put `mcp.Connect` in the worker executable and register its
tools there to get worker-side MCP execution. The application needs matching
tool contracts to build its proxies. Contract-only descriptors let the
application register proxies without opening another MCP connection. The generic worker protocol does not
discover MCP servers or launch processes based on an MCP configuration. Code's
managed launcher supplies that bootstrap and catalog exchange. See
[MCP configuration and deferred exposure](../../../code/03-reference/03-tools/02-mcp-configuration.md).

## Managed ZenLoop Code tool containers

```text
Host                         Managed Docker container
Agent + model clients
        |
Tool proxies -- mTLS/gRPC --> Tool worker
               Docker stdio      |-- file tools, Bash, Python, extensions
                                 |-- MCP client -- stdio --> MCP server
                                 `-- /workspace (writable project mount)
```

1. The operator selects a trusted, prebuilt image using `--tool-container IMAGE`.
   Code resolves it to an image ID on a local Docker daemon. The host keeps
   provider clients, credentials, model calls, and control tools such as messaging
   and agent dispatch.
2. Each top-level session or run gets a container. Forks, team members, workflow
   steps, and model-launched child runs share the owning scope where applicable.
   The manager sends bootstrap data over attached standard I/O, including a
   per-launch worker TLS identity and the stdio MCP configuration.
3. The worker applies its socket policy, constructs tools, starts the configured
   MCP subprocesses, and fetches their catalogs before session admission. Each
   configured server gets one process per worker scope. Calls reuse its
   connection, and MCP connection changes require a fresh scope. The
   catalog tells the host which contracts, MCP sources, and compiled skills are
   available. Code binds tool proxies and applies normal agent capability policy
   and deferred loading. Startup fails if the worker cannot build its catalog.
4. Calls run inside the container using the worker's workspace and execution
   context. The MCP client forwards MCP tool, resource, and prompt operations
   over the server's standard I/O. The offline Python bridge exposes only its
   supported coding tools permitted for the caller. MCP is a separate tool path.
5. The owning scope requests logical-session closure, then removes the container.
   The worker closes MCP connections during graceful shutdown. Container removal
   stops any remaining processes.
   The project mount persists, including changes made by tools and MCP servers.
   The manager checks its leases at startup to reclaim stale managed containers.

The container has no external network and accepts stdio MCP only. The stdio
command must be available in the image or workspace. Use `./server` for an
executable relative to the configured working directory, or run an interpreter
from the image with a workspace-relative script argument. The working directory
defaults to `/workspace`; relative `cwd` is resolved from there, and absolute
project-local paths are translated to workspace-relative paths. The server
inherits the container environment plus its configured `env`. Anything explicitly
passed in that environment or stored in the mounted checkout is accessible to
code with sufficient permissions inside the container.

The worker runs as a non-root user with a read-only root filesystem, a writable
temporary filesystem, and CPU, memory, and process limits. Docker supplies network
isolation and the worker blocks opening pathname Unix sockets. The worker and its
tools share the same container boundary and the writable project. Independent
top-level containers using the same checkout can still see one another's file
changes. See [build and run the managed image](../../../code/04-guides/04-deployment/02-container-deployment.md#managed-offline-tool-containers).

An operator can also approve a [gateway-backed MCP connector](../../../code/04-guides/02-gateway-backed-connectors.md).
Code launches a dedicated connector container for the owning scope and merges
its catalog with the offline catalog. The connector has no checkout mount and
receives only a delegated gateway JWT. The gateway keeps the upstream key.
Closing the scope removes the connector and its private network. The
operator-owned gateway continues serving other scopes.

## Self-managed ADK workers

The application dials an externally provisioned worker with `toolworker.Dial`
and registers `client.Tools()`. The worker registers its own implementations with
`toolworker.NewServer`. Each process constructs its own dependencies. The SDK
does not provision the worker, its credentials, or its storage.

The client checks readiness over mutual TLS and opens a logical session. It
compares protocol version and fingerprints of the requested tool names, schemas,
and foreground requirements. The worker checks client identity, session
ownership, tool grants, and input arguments. The application validates returned
data. The call exchanges a tool name, an execution ID, JSON arguments, and a
structured result. The worker supplies cancellation, a local call ID, its
filesystem, and identity allocation through its own `tool.Context`. Application
agent objects, model clients, and credentials stay in the application process.

The service supports one active logical session per worker. By default it accepts
four concurrent executions, up to 4,096 execution IDs per session, 1 MiB of
arguments or result data and content, and two minutes per execution. The managed
Code worker sets 16 concurrent calls, 100,000 execution IDs, and 8 MiB payloads.
Each worker deployment determines its actual filesystem, network, and credentials.

## Cancellation and failures

- Canceling a call propagates to the worker. Go handlers must cooperate, and
  Bash and Python cancellation stops owned process groups. Detached processes
  can persist until their container is removed. Cancellation does not undo a
  completed file mutation or MCP side effect.
- The worker retains execution IDs for the logical session and rejects duplicate
  IDs. Calls are not replayed automatically. `client.Execution(ctx, id)` queries
  retained status without returning the original result. Its `State` is
  `toolworker.ExecutionRunning`, `ExecutionSucceeded`, `ExecutionFailed`, or
  `ExecutionCanceled`. A transport failure or
  oversized result can leave the caller uncertain about side effects.
- Closing a self-managed client requests cancellation and waits for the session to
  clean up. A caller deadline can end that wait while cleanup continues. The
  deployment owns the worker process and storage. An application crash can leave
  a self-managed session allocated until the worker is restarted.

See [self-managed worker deployment](../../04-guides/02-deploy-an-adk-tool-worker.md),
[tool worker architecture](../../02-architecture/04-containerization/01-tool-workers.md), and
[per-command sandboxes](../../../code/03-reference/03-tools/03-command-sandboxing.md).
