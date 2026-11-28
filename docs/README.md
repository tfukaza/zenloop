# Documentation

Zenloop provides a Go agent development kit (ADK) and Zenloop Code, a coding CLI and harness built on it. Choose a section to explore the runtime or find an API, command, or configuration reference.

- **Zenloop ADK** · [Architecture](sdk/architecture/agents.md) · [First agent](sdk/first-agent.md) · [API reference](sdk/README.md)
- **Zenloop Code** · [Architecture](code/architecture/agents.md) · [First coding task](code/first-task.md) · [API reference](code/README.md)

Start with the [usage reference](code/usage.md) for CLI commands, SDK examples,
configuration, skills, and development checks. The [roadmap](plans/roadmap.md) records
future work; completed plans and measurements live in [the archive](archive/README.md).

## Current contracts

- [Deferred tools](sdk/deferred-tools.md): shared metadata search and native loading.

- [Callback contracts and lifecycle](sdk/callbacks.md)
- [Readable identities](sdk/identities.md)

- [Sessions, agents, and callbacks](sdk/session-agent-design.md), [agent lifetime](sdk/agent-lifecycle.md), and [background work](sdk/background-work.md)
- [Runtime configuration](sdk/runtime-configuration.md) and [catalog refresh](sdk/catalog-refresh.md)
- [Tool call workers](sdk/tool-workers.md), [MCP configuration](code/mcp.md), and [self-managed ADK worker deployment](sdk/tool-worker-deployment.md)
- [Gateway-backed MCP connectors](code/mcp-connectors.md)
- [Coding tools](code/coding-tools.md), [file edits](sdk/edit-tool.md), and [sandbox execution](code/sandbox-execution.md)
- [Immutable model and history values](sdk/immutable-model.md)
- [Context compaction](sdk/compaction.md), [structured results](sdk/structured-results.md), and [provider reasoning](sdk/reasoning-providers.md)
- [Native decision models](sdk/decisions.md)
- [Prompt caching defaults and verification](sdk/prompt-caching.md)
- [Credentials and signed macOS builds](code/credentials.md)
- [Deployment demo roadmap](plans/deployment-demos.md) and [local keychain demo](code/deployment-local.md), and [container environment demo](code/deployment-container.md)
- [Messaging contract](sdk/messaging.md) and [architecture and remaining phases](plans/agent-messaging-plan.md)
- [Code broker setup and service contract](code/broker.md)
- [Queue CPU and memory review](development/queue-performance-review.md)
- [Permanent resource workloads and diagnostics](../experiments/broker/RESOURCES.md)
- [Resource baseline and allocation findings](development/resource-baseline.md)
- [Tool discovery experiment](../experiments/tool-discovery/README.md): schemas versus describe, including caching, cost, and latency.
- [SWE-bench coding pilot](../experiments/swebench/README.md): one historical Python issue for Zenloop, Pi, and Claude Code.
- [Resource optimization analysis and test gaps](development/resource-optimization-analysis.md)
- [Resource optimization results](development/resource-optimization-results.md)
- [Immutable SDK and remaining resource optimization results](development/resource-optimization-final.md)
- [Production position pagination](sdk/production-pagination.md): tool contracts, validation, and production resource measurements.
- [Pagination experiment](development/pagination-evaluation.md): original measured comparison of rescan, position, and live cursors.

## Future work

- [Zenloop Code daily-use backend and desktop app](plans/zenloop-code-desktop-plan.md)
- [Zenloop Code Phase 1 working draft](plans/zenloop-code-phase-1-plan.md): agents, local messaging, teams, workflows, and optional containers.
- [Feature ideas: agent forks and compiled skills](plans/feature-ideas.md)
- [Web UI phases](plans/web-ui-plan/README.md)
- [Credential proxy](plans/credential-proxy-plan.md)
- [Tier 3 Agentgateway deployment](code/deployment-agentgateway.md)
- [OpenShell deployment](code/deployment-openshell.md)
- [Security and isolation](plans/security-todo.md)
- [Tiered agent and tool isolation](code/isolation-architecture.md)
- [Tool and subagent ideas](plans/tools-subagents-todo.md)
- [Deferred agent-definition work](plans/agent-definition-plan/future-work.md)

Archived documents are historical evidence, not current API documentation.
Package names, commands, resource measurements, and implementation status inside
those snapshots describe their original date.

- [Cross-process Code messaging](code/deployment-broker.md)

- [Agent tracing](sdk/tracing.md): native operation records, local JSON files, and OpenTelemetry export.

- [Bundled skills and resources](sdk/bundled-skills.md): Go authoring, namespaces, compiled scripts, and per-agent catalogs.
