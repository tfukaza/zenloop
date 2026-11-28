# Zenloop roadmap

Zenloop is an SDK-first, headless Go agent runtime with a separate coding harness
and an optional Code broker. Keep ownership explicit, APIs
small, and dependencies optional. Prefer standard-library and operating-system
facilities when they meet the required behavior.

## Planned work

- [Web UI](web-ui-plan/README.md): session management, conversations, queued-message editing, and background-work visibility; code-diff views belong in IDEs.
- [Messaging phases](agent-messaging-plan.md): delivery customization and selected tools are implemented; declarative queue memberships and team startup are deferred for joint design with agent snapshots.
- [Credential proxy](credential-proxy-plan.md): use independent FOSS gateways for credentials; the Code broker owns messaging only.
- [Deployment demonstrations](deployment-demos.md): qualify local keychain, single-container CI, Agentgateway, Code broker messaging, and OpenShell one use case at a time.
- [Agent definitions](agent-definition-plan/future-work.md): deferred YAML convenience features, tags, and runtime discovery improvements.
- [Tools and subagents](tools-subagents-todo.md): programmatic tool execution and deferred composition ideas.
- Session and team snapshots with restart recovery.
- Optional MCP integration; unused integrations allocate no resources.
- Review unified tracing and observability, word-based identity coverage, and event/termination tools.
- fork() tool

## Future isolation and interoperability

A process shares its OS access policy. Independently isolated agents require
explicitly launched processes or sandbox backends; the runtime must never
silently relaunch or relax isolation. The host agent loop and trusted Go tools
remain in the host process. See [security notes](security-todo.md) and
[the execution-adapter contract](../code/sandbox-execution.md).

Explore a rebuilt Bassfish, A2A interoperability, and Code broker orchestration across
processes or hosts only when requirements justify them. A2A adoption, remote
transport, browser automation, YAML templating, and graph-oriented orchestration
remain open design questions, not current guarantees.

Historical design inventories and review reports are retained in
[docs/archive](../archive/README.md).
