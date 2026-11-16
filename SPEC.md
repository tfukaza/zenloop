# Zenloop roadmap

Zenloop is an SDK-first, headless Go agent runtime with a separate coding harness
and optional Zenloop Garden messaging service. Keep ownership explicit, APIs
small, and dependencies optional. Prefer standard-library and operating-system
facilities when they meet the required behavior.

## Planned work

- [Web UI](docs/web-ui-plan/README.md): session management, conversations, queued-message editing, and background-work visibility; code-diff views belong in IDEs.
- [Messaging phases](docs/agent-messaging-plan.md): delivery customization and selected tools are implemented; declarative queue memberships and team startup are deferred for joint design with agent snapshots.
- [Credential proxy](docs/credential-proxy-plan.md): use independent FOSS gateways for credentials; Garden owns messaging only.
- [Deployment demonstrations](docs/deployment-demos.md): qualify local keychain, single-container CI, Agentgateway, Garden messaging, and OpenShell one use case at a time.
- [Agent definitions](docs/agent-definition-plan/future-work.md): deferred YAML convenience features, tags, and runtime discovery improvements.
- [Tools and subagents](docs/tools-subagents-todo.md): programmatic tool execution and deferred composition ideas.
- Session and team snapshots with restart recovery.
- Optional MCP integration; unused integrations allocate no resources.
- Review unified tracing and observability, word-based identity coverage, and event/termination tools.
- fork() tool

## Future isolation and interoperability

A process shares its OS access policy. Independently isolated agents require
explicitly launched processes or sandbox backends; the runtime must never
silently relaunch or relax isolation. The host agent loop and trusted Go tools
remain in the host process. See [security notes](docs/security-todo.md) and
[the execution-adapter contract](docs/sandbox-execution.md).

Explore a rebuilt Bassfish, A2A interoperability, and Garden orchestration across
processes or hosts only when requirements justify them. A2A adoption, remote
transport, browser automation, YAML templating, and graph-oriented orchestration
remain open design questions, not current guarantees.

Historical design inventories and review reports are retained in
[docs/archive](docs/archive/README.md).
