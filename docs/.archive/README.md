# Historical archive

These completed plans, reviews, and measurements describe the code and commands
at the time they were written. Their measurements and historical package names
are preserved; use [current documentation](../README.md) for supported APIs.
Some reports refer to local benchmark artifacts or source paths from the time
they were written.

- [Prototype inventory](prototype-inventory.md) and [project report](PROJECT_REPORT.md)
- [Completed agent-definition phases](agent-definition-plan/)
- [Completed messaging phases](agent-messaging-plan/)
- [CPU, memory, and dependency review](efficiency-dependency-review.md)
- [Memory profile](memory-profile.md)
- [Messaging backend evaluation](messaging-backend-evaluation.md)
- [Garden evaluation](zengarden-evaluation.md), [channels](zengarden-channels-evaluation.md), and [integrated resource gate](zengarden-integrated-evaluation.md)
- [Phase 1 review](phase1-review.md) and [follow-up](phase1-review-followup.md)
- [Haiku comparison](haiku-harness-comparison.md) and [async audit](messaging-async-audit.md)

## Plan review

The [roadmap](../plans/README.md) links to the remaining work.

The original [tool worker](tool-worker-test-design.md) and
[native tracing](tracing-test-design.md) test designs document their
implementation reviews.

| Plans | Status at review |
| --- | --- |
| [SDK session cleanup](sdk-session.md) | Agent phases, close signals, and agent-owned cleanup errors shipped. |
| [SDK session ownership](sdk-session-state.md) | Private task state, session field groups, agent telemetry, and the fork checkpoint schema shipped. |
| [SDK directory organization](sdk-directory-organization.md) | Feature packages and public-API integration suites shipped. |
| [Provider client plan](provider-client-model-api-plan.md) and [discussion draft](provider-client-model-api-draft.md) | Named clients and typed model selection shipped. The discussion draft was superseded by the implementation plan. |
| [Skills, MCP, and images](skills-and-mcp-plan.md), [bundled resources draft](bundled-resources-plan.md), and [MCP integration draft](mcp-integration-plan.md) | Skills, resource reloads, deferred tools, optional MCP, and image input shipped under the consolidated plan. It superseded both standalone drafts. |
| [Forks and compiled skills](feature-ideas.md) | Both shipped. The SDK has `Session.Fork`, the optional `fork_agent` tool, and compiled skill instructions, assets, and script handlers. |
| [Agent definitions](tools-subagents-todo.md) and [original future-work notes](agent-definition-plan/future-work.md) | Definitions, background work, and conversation restore shipped. Open ideas are in the [agent definition backlog](../plans/agents-and-messaging.md#agent-definition-and-tool-follow-ups). |
| [Per-agent capabilities](agent-capability-plan.md) | Skill assignment, scoped file access, and per-agent MCP attachment shipped. [Deferred subagents, inline definitions, and MCP exposure questions](../plans/agents-and-messaging.md#deferred-subagent-capabilities-and-mcp-exposure) remain open. |
| [Messaging design](agent-messaging-plan.md), [explicit delivery](agent-messaging-plan/03-explicit-delivery.md), [idle wakeup](agent-messaging-plan/04-automatic-scheduling.md), and [tools](agent-messaging-plan/05-tools-examples.md) | Delivery customization and tools shipped. [Messaging follow-ups](../plans/agents-and-messaging.md#messaging-follow-ups) track deferred broker and team setup. |
| [Stable prompts](system-prompt-metadata.md), [retained runtime updates](runtime-context.md), and [system notices](system-notices.md) | Prompt sections, retained updates, and request-only notices shipped. [Long-session evaluation](../plans/runtime-evaluation.md#long-session-runtime-context-evaluation) remains open. |
| [Browser plan](web-ui-plan/README.md), [observation](web-ui-plan/02-session-observation.md), [local backend](web-ui-plan/03-local-backend.md), and [Solid console](web-ui-plan/04-solid-console.md) | The browser prototype is in Git history. The SDK observer and headless worker still support [queue editing follow-ups](../plans/code-workspace.md#editable-message-queues). |
| [Desktop plan](zenloop-code-desktop-plan.md) and [Phase 1 backend plan](zenloop-code-phase-1-plan.md) | The backend, persistence, forks, teams, workflows, and offline tool containers shipped. The [native workspace and backend follow-ups](../plans/code-workspace.md#native-zenloop-code-workspace) remain open. |
| [Deployment demos](deployment-demos.md), [credential proxy](credential-proxy-plan.md), [isolation tiers](isolation-architecture.md), and [security notes](security-todo.md) | The demos, native gateway configuration, and tool workers shipped. [Deployment qualification](../plans/deployments-and-isolation.md#deployment-qualification-follow-ups) and [isolation follow-ups](../plans/deployments-and-isolation.md#isolation-and-interoperability-follow-ups) remain open. |
