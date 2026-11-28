# Phase 2: Go subagent declarations

Status: implemented. [Plan index](../../plans/tools-subagents-todo.md).

## Outcome

Go agents declare available subagents through `Subagents []*sdk.Agent`.
Session construction prepares the reachable definition graph without creating
runtime children. There is no session catalog or constructor registry.

## Sample: declare and inspect specialists

This fragment assumes `selectedModel` implements `model.Model`. Each definition
supplies its own model; this phase adds no parent-model inheritance.

```go
reviewer := &sdk.Agent{
    Name:        "reviewer",
    Description: "Reviews code for correctness and security.",
    Parameters: agentctx.AgentParameters{
        Model:        selectedModel,
        SystemPrompt: "Review the supplied code carefully.",
    },
}

tester := &sdk.Agent{
    Name:        "tester",
    Description: "Checks changes with focused tests.",
    Parameters: agentctx.AgentParameters{
        Model:        selectedModel,
        SystemPrompt: "Validate the requested change with relevant tests.",
    },
}

// A future reviewer instance may delegate to another reviewer instance.
reviewer.Subagents = []*sdk.Agent{reviewer, tester}

coder := &sdk.Agent{
    Name: "coder",
    Parameters: agentctx.AgentParameters{
        Model:        selectedModel,
        SystemPrompt: "Implement the requested change.",
    },
    Subagents: []*sdk.Agent{reviewer, tester},
}

session, err := sdk.NewSession(ctx, sdk.SessionConfig{
    WorkingDir: projectDir,
    Root:       coder,
})
if err != nil {
    return err
}
defer session.Close(context.Background())

for _, child := range session.Subagents() {
    fmt.Println(child.Name, child.Description)
}
```

The list is a declaration of available recipes, not a command to launch them.
A self-reference describes another possible instance, not an existing child.

## Preparation and validation

- Allow self-references, indirect cycles, and shared definitions. Prepare each
  unique source definition once per session, preserving graph identity and order.
- Fully validate all reachable definitions: required model, execution defaults and
  limits, tool schemas, and skill metadata. A bad unused descendant rejects the
  session with `ConfigError` identifying the offending definition.
- Each definition appearing as a child needs a nonblank name and description.
  Reject nil children and duplicate sibling names, including repeated references
  to the same child. Names are case-sensitive and need not be globally unique.
- Preserve existing root metadata rules unless the root also appears as a child.
- Evaluate `Tool.Definition()` metadata to validate and compile static schemas.
  Do not execute tools, invoke behavior callbacks, call models, read skill bodies,
  or create runtime children during construction. Skill reads remain lazy.
- Check cancellation while preparing the graph; do not publish a partial session
  or leave session-owned resources open after failure.

## Ownership and inspection

Session construction captures metadata, parameter values, callbacks, and selection
slices throughout the graph. Later source edits do not reconfigure that session.
Model/tool implementations and callback captures retain their existing shared
ownership; no implicit cloning or mandatory factory is introduced.

`Session.Subagents()` returns independently owned direct-child metadata:

```go
type SubagentInfo struct { // In agentctx.
    Name        string
    Description string
}
```

The same `[]agentctx.SubagentInfo` appears in `AgentSnapshot.Subagents` and
`ctx.Agent.Subagents` for tools/callbacks. Views preserve declaration order and
contain no runtime IDs or nested graph. Mutating a view does not change later
inspection. Cycles therefore do not make inspection recursive.

`Session.Agents()` still contains only actual runtime instances: currently the
root. Declarations do not add roster entries, prompt sections, or delegation tools.

## Validation targets and remaining work

Coverage must protect cycles/shared nodes, full reachable validation, source and
inspection snapshot isolation, preparation cancellation, and the absence of child
execution or skill-body reads. Existing root lifecycle and model requests remain
unchanged. Test and implementation review and normal repository checks apply.

Actual spawning, messaging, independent child histories, and parent/child lifetime
management remain [future work](../../plans/agent-definition-plan/future-work.md). File-defined named subagents and
automatic discovery remain phase 3.
