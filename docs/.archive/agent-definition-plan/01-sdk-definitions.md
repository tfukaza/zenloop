# Phase 1: SDK definitions and package boundaries

Status: implemented. [Plan index](../tools-subagents-todo.md).

## Outcome and public API

Applications construct a reusable `sdk.Agent` and pass its reference
as `sdk.SessionConfig.Root`. Runtime agents own their identities and histories.

```go
type Agent struct {
    Name        string
    Description string
    Parameters  agentctx.AgentParameters
    Tools       []tool.Tool
    Skills      []skill.Definition
    Callbacks   AgentCallbacks
    Subagents   []*Agent // Added in phase 2.
}
```

The canonical `agentctx.AgentParameters` contains `Model`, `SystemPrompt`,
`MaxModelCalls`, `MaxConcurrentTools`, `ModelTimeout`, and `ToolTimeout`.
Zero limits use the existing defaults. There is no live parameter mutation API.

## Sample: define and run a root agent

Imports use `github.com/tfukaza/zenloop/sdk` and its `agentctx`, `model`, `tool`,
and `skill` subpackages. This fragment assumes an application-supplied
`selectedModel`; enclosing function and error-reporting policy are omitted.

```go
coder := &sdk.Agent{
    Name:        "coder",
    Description: "Implements and validates code changes.",
    Parameters: agentctx.AgentParameters{
        Model:         selectedModel,
        SystemPrompt:  "Complete the requested coding task.",
        MaxModelCalls: 20,
    },
}

session, err := sdk.NewSession(ctx, sdk.SessionConfig{
    WorkingDir: projectDir,
    Root:       coder,
})
if err != nil {
    return err
}
defer session.Close(context.Background())

run, err := session.Start("Explain how this project is organized.")
if err != nil {
    return err
}
result, err := run.Wait(ctx)
if err != nil {
    return err
}
fmt.Println(result.Text)
```

Optional prompt behavior is attached before constructing the session:

```go
coder.Callbacks.SystemPrompt = func(ctx sdk.PromptContext) (string, error) {
    return ctx.Agent.Parameters.SystemPrompt +
        "\nExplain your changes clearly.", nil
}
```

Without the callback, static guidance is used. A non-nil callback replaces it
before every model call; empty output intentionally suppresses static guidance,
and callback errors propagate. Existing native system-prompt routing is retained.

## Ownership, packages, and file-only skills

- Session construction snapshots name, description, parameter values, and tool
  and skill selections. Editing a source definition does not reconfigure an
  existing instance. Returned parameter/metadata snapshots are independent.
- Model/tool implementations and captured callback state remain shared under
  their existing contracts. Copying a definition does not clone application state.
- `/sdk` contains the runtime, shared contexts, model/provider/tool contracts,
  file-based skill loading, and filesystem confinement. Model-visible tool DTOs
  are `model.ToolDefinition`, `model.ToolCall`, and `model.ToolResult`, independent
  of executable tools so shared contexts can contain typed model parameters.
- `/code` contains YAML configuration and harness discovery/frontmatter parsing. The CLI consumes this layer. SDK dependencies exclude YAML and `/code`.
- `skill.Definition` holds only `Name`, `Description`, and a workspace-relative
  `SKILL.md` path. No instruction text or loading callback is supported. Selected
  files load on demand through `load_skill` with confinement, cancellation,
  UTF-8 validation, and the existing read limit.

SDK applications can supply file references explicitly:

```go
coder.Skills = []skill.Definition{
    {
        Name:        "code-review",
        Description: "Review code for correctness and security.",
        Path:        "skills/code-review/SKILL.md",
    },
}
```

Alternatively, `code.DiscoverSkills(ctx, files, roots)` is the low-level helper
for explicit confined metadata discovery. The caller owns that handle. The later
[phase 3 harness](03-harness-discovery.md) now supplies automatic `.agent/`
discovery through `code.LoadSession` and `code.NewSession`; obsolete build/path
configuration APIs have been removed. The SDK itself still discovers no files.

## Validation

Test design and actual tests received independent review before final code review.
Coverage includes static/callback precedence, empty/error callback results,
definition/snapshot ownership, lazy file reads, metadata validation, and existing
lifecycle/provider/filesystem regressions. Existing test/benchmark names were
retained through the package moves. Race tests, vet, vendor build checks, and SDK
YAML-dependency isolation are required validation for this phase.

This phase introduced no subagent declarations or automatic discovery. Those
arrived in phases 2 and 3 respectively. Runtime spawning is covered by the later
[background-work implementation](../../public/adk/03-reference/03-runtime/07-background-work.md).
