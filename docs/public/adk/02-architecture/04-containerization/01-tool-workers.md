---
slug: sdk/architecture/workers
---

# Tool workers

A tool worker runs selected tools in a separate process. The host keeps the agent loop and its conversation. This lets the host send a file-processing call to a worker with access to just the workspace needed for the job.

## From proxy to worker

The host registers a tool proxy with the tool's description and input schema. The host and worker authenticate each other with mutual TLS. They agree on the tool names and contracts for a worker session. For each call, the worker checks the session owner, tool grant, and input before running its local implementation. The host checks the returned result before adding it to the conversation.

```mermaid
flowchart TD
accDescr: The agent runtime invokes a tool proxy. The proxy exchanges arguments and results with the worker over mutual TLS. The worker uses its own workspace.
    Host[Agent runtime] --> Proxy[Tool proxy]
    Proxy <-->|Arguments and results over mutual TLS| Worker[Tool worker]
    Worker --> Workspace[Worker workspace]
```

## Resource boundaries

The worker constructs its own tools and uses its own workspace and process permissions. The host keeps its model connection and credentials. The tool protocol exchanges calls and results, so the data your application puts in those calls is visible to the worker. Any tool that stays in the host continues to run with host permissions.

## Deployment

The same tool protocol works for a separate process, a container, a VM, or a dedicated machine. The operator chooses the worker's filesystem, environment, and network access. A process running as the same user as the host can still reach that user's files. A container can restrict mounts, networking, and resource use. A VM or dedicated machine can give the worker its own kernel and storage.

Mutual TLS protects the tool connection. The worker's deployment controls what its code can access. Closing a worker session ends its calls. The deployment owns process teardown and any files that remain.

[Deploy an ADK tool worker](../../04-guides/02-deploy-an-adk-tool-worker.md)
