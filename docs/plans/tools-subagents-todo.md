# Agent definitions: phased design plan

Status: all three agent-definition phases are implemented. Background tools and
multi-agent execution are also implemented; see [background work](../sdk/background-work.md).
The historical phase plans below cover definitions, declaration, and loading.

## Review order

| Phase | Outcome | Plan and sample code |
| --- | --- | --- |
| 1 (implemented) | Separate SDK and harness responsibilities; define a Go-first agent recipe and static prompt fallback. | [SDK definitions and package boundaries](../archive/agent-definition-plan/01-sdk-definitions.md) |
| 2 (implemented) | Declare, validate, and inspect Go subagents through reusable definition references. | [Go subagent declarations](../archive/agent-definition-plan/02-subagent-declarations.md) |
| 3 (implemented) | Discover the harness baseline, file subagents, and skills automatically. | [Coding-harness discovery](../archive/agent-definition-plan/03-harness-discovery.md) |

Each phase has its own examples, acceptance checks, and scope boundary. Examples
use the current API. Each phase builds on the previous one; no phase requires
implementing the future backlog.

## Shared decisions

- Go SDK construction is primary; file-based configuration belongs to `/code`.
- A definition is a recipe; an agent instance owns its identity and conversation.
- Sessions own runtime instances, filesystem access, and lifecycle. The coding
  harness configuration supplies its shared baseline; the SDK stays explicit.
- Make clean API/import cutovers and update affected callers and documentation.
- File discovery and explicit capability selection are separate operations.

## Review and validation workflow

For each implementation phase, design concrete tests first and obtain the
repository-required independent test review before production coding. Then
implement, validate, and obtain a separate code review. Use deterministic fake
models; do not require paid inference. Run focused tests, relevant race checks,
vet, and the provider build matrix. Check dependency boundaries after moving
packages and keep runnable examples current.

## Deferred work

[Future tools, multi-agent runtime, and other deferred capabilities](agent-definition-plan/future-work.md)
remain outside these historical phases. Runtime spawning, completion delivery,
and embedded messaging are now implemented; persistence and the programmatic
tool-calling experiment remain deferred.

## Next step

Per-instance
callback-state initialization remains an open, separate refinement; these phases
do not introduce a factory or claim that copying a definition clones state.
