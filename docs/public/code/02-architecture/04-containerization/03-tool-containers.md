---
slug: harness/architecture/tool-containers
---

# Managed tool containers

In managed container mode, Code starts an offline Docker worker for a top-level session or run. Agent loops, provider requests, and control tools such as agent dispatch and messaging stay in the Code host. File tools, Bash, Python, and supported extensions run in the worker. Related agents and workflow steps can share the worker. Each Python call starts a subprocess inside that worker, and its bridge calls run there too.

```mermaid
flowchart TD
accDescr: Code makes model requests with host credentials. A separate tool call path uses the offline Docker worker and its writable project mount.
    Code[Code host] -->|Model request| Provider[Model endpoint]
    Code -->|Tool call| Worker[Offline worker]
    Worker --> Project[Writable project]
```

## Filesystem access

The worker runs as a non-root user with a read-only root filesystem, temporary writable storage, and CPU, memory, and process limits. Docker disables external networking. Code communicates with the worker over an authenticated tool connection carried by Docker's attached standard I/O.

The project is a writable mount. Agents sharing a worker can see one another's edits, and even separate workers can see those edits if they mount the same checkout. File tools apply the calling agent's workspace rules. Shell commands and local MCP processes can access files their container user can reach, so keep host secrets out of the mounted project.

## Lifetime

Closing the owning scope removes the worker container and stops its processes. Changes made to the mounted project stay on disk.

[Deploy a managed tool container](../../04-guides/04-deployment/02-container-deployment.md#managed-offline-tool-containers)
