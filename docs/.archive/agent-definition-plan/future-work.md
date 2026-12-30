# Future tools and multi-agent runtime

Status: deferred design notes. These ideas are not part of the three agent-definition phases.

[Back to the plan](../tools-subagents-todo.md).

Background tools, asynchronous spawning, optional waits, automatic completion
messages, retained agents/tasks, and embedded messaging are now implemented.
See [background work](../../public/adk/03-reference/03-runtime/07-background-work.md) and
[runtime operations](../../public/adk/03-reference/03-runtime/09-runtime-configuration.md) for current APIs and examples.

## Deferred capabilities

Inter-agent steering, automatic deletion policies, durable restoration, native
dynamic Go plugins, and external-process extension mechanisms remain future work.
Named tool binding and easier typed tool authoring remain separate refinements.
Per-instance callback-state initialization also remains an open refinement;
copying a definition does not clone captured application state.

OS isolation across ZenLoop processes, a greenfield Bassfish communication layer,
and possible A2A interoperability/orchestration are recorded as
[phase 3 work](../security-todo.md#phase-3-os-isolation-and-communication-between-instances).
A2A remains an open question; current planning focuses on one ZenLoop process.

## Deferred idea: programmatic tool calling

Brainstorming only; no runtime or implementation approach selected.

- Explore an optional `execute_code` tool so generated scripts can compose an
  agent's registered Go tools using loops, conditions, and intermediate values.
  Ordinary filesystem scripts and shell execution remain sufficient when a
  bridge to registered tools is unnecessary.
- Candidate script interface: `tools.call(name, args)`. Preserve current string
  results, expose tool failures as catchable script errors, and return only the
  script's selected final output to the model. Intermediate results stay in the
  runtime; nested calls remain observable through execution events.
- Consider extracting a shared dispatcher from the existing executor so direct
  model calls and script calls share schema validation, tool context, deadlines,
  panic handling, and events. Bind the bridge to the calling agent's allowed
  tools and session filesystem; initially exclude recursive `execute_code`.
- Give nested calls distinct IDs linked to the enclosing call. Share tool
  concurrency limits without letting an outer script hold a slot while waiting
  for nested calls. Propagate cancellation and join outstanding calls before
  disposing of runtime resources.
- Compare an embedded interpreter with an external runtime using a pipe-based
  request/response bridge. Evaluate dependencies, CPU and memory limits,
  interruption of infinite loops, and available capabilities before selecting
  an approach. A subprocess alone does not provide OS confinement.
- When revisiting, design and review tests for dependent calls, argument errors,
  tool allowlists, cancellation, concurrency at a limit of one, nested event
  identity, and final-output-only history. Account for partial side effects;
  script failure does not roll back completed tool calls.

## Runtime configuration Part 2

Background-tool and subagent wait/status/lifetime conventions are implemented.
See [background work](../../public/adk/03-reference/03-runtime/07-background-work.md).
