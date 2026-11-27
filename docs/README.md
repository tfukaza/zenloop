# Documentation

Start with the [usage reference](usage.md) for CLI commands, SDK examples,
configuration, skills, and development checks. The [roadmap](../SPEC.md) records
future work; completed plans and measurements live in [the archive](archive/README.md).

## Current contracts

- [Deferred tools](deferred-tools.md): shared metadata search and native loading.

- [Callback contracts and lifecycle](callbacks.md)
- [Readable identities](identities.md)

- [Sessions, agents, and callbacks](session-agent-design.md), [agent lifetime](agent-lifecycle.md), and [background work](background-work.md)
- [Runtime configuration](runtime-configuration.md) and [catalog refresh](catalog-refresh.md)
- [Container deployment and tool isolation](tool-worker-api-draft.md)
- [Coding tools](coding-tools.md), [file edits](edit-tool.md), and [sandbox execution](sandbox-execution.md)
- [Immutable model and history values](immutable-model.md)
- [Context compaction](compaction.md), [structured results](structured-results.md), and [provider reasoning](reasoning-providers.md)
- [Native decision models](decisions.md)
- [Prompt caching defaults and verification](prompt-caching.md)
- [Credentials and signed macOS builds](credentials.md)
- [Deployment demo roadmap](deployment-demos.md) and [local keychain demo](deployment-local.md), and [container environment demo](deployment-container.md)
- [Messaging contract](messaging.md) and [architecture and remaining phases](agent-messaging-plan.md)
- [Zenloop Garden setup and service contract](../garden/README.md)
- [Queue CPU and memory review](queue-performance-review.md)
- [Permanent resource workloads and diagnostics](../garden/evaluation/RESOURCES.md)
- [Resource baseline and allocation findings](resource-baseline.md)
- [Tool discovery experiment](../experiments/tool-discovery/README.md): schemas versus describe, including caching, cost, and latency.
- [SWE-bench coding pilot](../experiments/swebench/README.md): one historical Python issue for Zenloop, Pi, and Claude Code.
- [Resource optimization analysis and test gaps](resource-optimization-analysis.md)
- [Resource optimization results](resource-optimization-results.md)
- [Immutable SDK and remaining resource optimization results](resource-optimization-final.md)
- [Production position pagination](production-pagination.md): tool contracts, validation, and production resource measurements.
- [Pagination experiment](pagination-evaluation.md): original measured comparison of rescan, position, and live cursors.

## Future work

- [Zenloop Code daily-use backend and desktop app](zenloop-code-desktop-plan.md)
- [Zenloop Code Phase 1 working draft](zenloop-code-phase-1-plan.md): agents, local messaging, teams, workflows, and optional containers.
- [Feature ideas: agent forks and compiled skills](feature-ideas.md)
- [Web UI phases](web-ui-plan/README.md)
- [Credential proxy](credential-proxy-plan.md)
- [Tier 3 Agentgateway deployment](deployment-agentgateway.md)
- [OpenShell deployment](deployment-openshell.md)
- [Security and isolation](security-todo.md)
- [Tiered agent and tool isolation](isolation-architecture.md)
- [Tool and subagent ideas](tools-subagents-todo.md)
- [Deferred agent-definition work](agent-definition-plan/future-work.md)

Archived documents are historical evidence, not current API documentation.
Package names, commands, resource measurements, and implementation status inside
those snapshots describe their original date.

- [Multi-instance Garden orchestration](deployment-garden.md)

- [Tracing and telemetry](tracing.md): native operation records, local JSON files, and OpenTelemetry export.

- [Bundled skills and resources](bundled-skills.md): Go authoring, namespaces, compiled scripts, and per-agent catalogs.
