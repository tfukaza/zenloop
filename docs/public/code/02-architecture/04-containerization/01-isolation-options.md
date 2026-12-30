---
slug: harness/architecture/isolation
---

# Isolation options

Isolation starts with deciding what to contain. ZenLoop Code can put individual commands or a session's supported tools behind an execution boundary. You can also deploy the whole Code application inside a container or an externally managed sandbox.

| Placement | What runs there | What sets access |
| --- | --- | --- |
| Host tools, the default | The tool runs with Code's process permissions. | The host OS and the tool's own access checks. |
| Command sandbox | One Bash or Python invocation per sandbox. | The sandbox backend, its workspace mount, and any explicitly exposed host tools. |
| <span id="managed-tool-containers"></span>Managed tool container | A worker that handles supported tool calls for a session or run. | Code's offline Docker configuration and the mounted project. |
| Whole-application container or sandbox | Code itself, including its model clients and tools that run locally. | The external deployment's mounts, network rules, and credential handling. |

## Command sandboxing

Choose a command sandbox when you need a fresh execution environment for each Bash or Python invocation. Choose a managed tool container when a session's supported tools should share the same execution environment.

[Command sandboxes](02-command-sandboxes.md)

## Whole-application placement

With whole-application placement, Code's model client runs inside the outer container or sandbox. A direct client reads its provider key inside that environment. You can use a model gateway to keep the upstream key outside it. Tools that Code runs locally use its process permissions, and the outer runtime controls what the entire application can reach.

[Container deployment](../../04-guides/04-deployment/02-container-deployment.md)
