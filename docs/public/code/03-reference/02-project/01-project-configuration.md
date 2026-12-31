---
slug: harness/configuration
api: code/yaml
aliases:
  - configuration
  - harness/embedding
---

# Project configuration

Project configuration sets session-wide connections and limits, inherited defaults, and root overrides. The CLI discovers the project's `.zenloop` files. Go hosts can supply typed values and choose whether to load files.

Lists replace inherited lists. Nested model and limit fields merge. An Agent Markdown body's text supplies that agent's prompt.

## Configuration APIs

| Go API or file | Behavior |
| --- | --- |
| `code.Config.Clients` / `session.clients:` | Configures named provider clients. |
| `code.Config.Session` / `session:` | Configures session-wide limits, delivery behavior, and policy. |
| `code.Bindings` | Supplies host resources and integrations, including the workspace and tool implementations. |
| `code.BindSession` | Resolves typed configuration into the root definition and session options. |
| `sdk.NewSession` | Creates a session from the bound root and session options. |
| `code/yaml` | Loads `.zenloop/config.yaml` and project definitions for the CLI or a Go host. It is the only reader of these files. |
| `code/recipe`, `sdk/workflow` | Declare the agent, team, and workflow fields as Go types. They do not read files. |
| `defaults:` / `root:` | Sets inherited values and root overrides. Lists replace earlier lists. |

## Startup

Direct callers assemble `code.Config` and host-owned `code.Bindings`:

```go
configuration := code.Config{
    Root: recipe.AgentConfigUpdate{
        Model: recipe.ModelOverrides{Client: new("openai"), ID: new("your-model")},
    },
}
setup, err := code.BindSession(ctx, configuration, code.Bindings{WorkingDir: directory})
if err != nil { return err }
session, err := sdk.NewSession(ctx, setup.Root, setup.Config)
```

`BindSession` returns `code.SessionSetup`: `Root` is the bound agent definition,
while `Config` contains session-wide settings. `sdk.NewSession` requires the root
as a separate argument and returns a fully initialized session. A root is required;
construction does not make a model request.

### Startup context

By default, the system prompt contains the configured instructions and working
directory. Use `system_prompt_sections` to seed startup catalog context.

```yaml
root:
  system_prompt_sections: [identity, agents, channels]
```

The allowed sections are `identity`, `agents`, `channels`, `skills`, and `mcp`.
Omitting the field inherits the configured default. An empty list clears it.
In Go, use
`AgentParameters.SystemPromptSections`. See the
[SDK model request reference](../../../adk/03-reference/03-runtime/01-session-runtime.md#model-requests)
for provider placement and runtime updates.

### Provider effort and level

The model selection exposes native effort controls beside the model ID:

```yaml
defaults:
  model:
    client: openai
    id: gpt-6.1-sol
    reasoning_effort: high
```

Use `reasoning_effort` for OpenAI, Inception, and OpenRouter, `effort` for Anthropic, and
`thinking_level` for Google. Fields belonging to a different provider are rejected.
Omission inherits the current value; an explicit empty string clears it. Changing
provider clears inherited provider-specific settings. The same rules apply to a
separate compaction model. Advanced options such as summaries and thinking modes
remain in `model.options`; effort fields are no longer accepted there.

### Tool exposure

Select direct tools with `tools` and on-demand tools with `deferred_tools`. Each
deferred entry has a name and an optional mode. When ZenLoop manages discovery,
`suggested` lists the name and a short description at startup. `hidden` is the
default and keeps the entry out of the startup list. With hosted retrieval, the
provider controls visibility.

```yaml
defaults:
  deferred_tools:
    - name: lookup_product
      mode: suggested
    - name: internal_catalog
```

Both lists use the same tool registry. Register each name once. Eligible direct models default to provider discovery. For portable discovery, set `model.discovery: client` and select the host’s `tool_search` in `tools`. Use `model.discovery: hybrid` to load search matches through an eligible provider. Client and hybrid modes require the host to register `tool_search` through Go bindings. Use `tool_namespaces` to group assigned tools. See
[Deferred tool discovery](../../../adk/03-reference/01-capabilities/02-deferred-tool-discovery.md).


### OpenRouter routing

The OpenRouter Responses adapter is available as `openrouter` in default builds and through the
`zenloop_openrouter` provider build tag. Set `OPENROUTER_API_KEY` before running.
For example, `.zenloop/config.yaml` can select an OpenRouter model and routing policy:

```yaml
session:
  clients:
    router:
      provider: openrouter
defaults:
  model:
    client: router
    id: your-openrouter-model-id
    reasoning_effort: high
    options:
      provider:
        sort: latency
        require_parameters: true
```

In Go, pass `openrouter.Options` through `code.ModelDefinition.Options`; it uses
the same typed fields as direct SDK model selection. The CLI can use the default
client with `zlc --client openrouter --model "$ZENLOOP_MODEL" --prompt 'Hello'`.
OpenRouter routing preferences are optional and run on OpenRouter's servers.

## YAML project files

Load the fixed `.zenloop` layout explicitly:

```go
import codeyaml "github.com/tfukaza/zenloop/code/yaml"

configuration, err := codeyaml.Load(ctx, directory)
if err != nil { return err }
setup, err := code.BindSession(ctx, configuration, bindings)
```

The adapter also supplies `LoadSession`, `NewSession`, `LoadClientDefinitions`,
and `LoadCompaction`. Reload through the invoking agent’s
`Session.Reload`, `ReloadSkills`, or `ReloadDocs` methods; see [reloads](02-configuration-reloads.md).
The CLI invokes the adapter before execution. Binding and construction make no
model requests. API configuration never rewrites files automatically.

The root YAML format is:

```yaml
session:
  work_limits:
    max_background_tools: 2
    max_subagents: 4
  work_queue:
    limits:
      max_messages: 8
  policy:
    tools:
      deny: [bash]
defaults:
  tools: [read, search, glob]
  model:
    client: openai
    id: your-model
root:
  name: coder
  subagents: [reviewer]
```

Agent Markdown frontmatter contains per-agent overrides, and its body is
the agent prompt. The loader discovers project documentation under `.zenloop/docs/`
and skills under `.agents/skills/*/SKILL.md`.

Each YAML agent definition in `.zenloop/agents/` declares `version: 1`,
`kind: Agent`, and a unique `name` along with agent settings such as
`description` and `system_prompt`. The directory also accepts Markdown agents
with YAML frontmatter and a prompt body.

`resume_on_child_reply` is an agent setting that defaults to `true`. Set it to
`false` on a parent so child answers enter its conversation while it stays
idle. An active parent can read those answers at its next run boundary.

Team definitions in `.zenloop/team/` and workflow definitions in
`.zenloop/workflows/` are YAML files that declare `version: 1`, `kind: Team` or
`kind: Workflow`, and a `name`. A team role's `agent` and a workflow step's
`definition` refer to another definition: `agent:NAME`, `team:NAME`, or
`workflow:NAME` selects a named definition, and any other value is a file path
relative to the file that contains the reference. A team role, and a step that
sets `reuse`, must select an agent.

## Capabilities and policy

Registered catalogs retain implementations even when disabled. `tools`, `skills`,
and `subagents` select initial capabilities from those catalogs. Built-in tools,
host-supplied tools, discovered skills, and named agent definitions remain
available for subsequent named selection. Skill bodies load only when requested;
registered agent recipes do not spawn runtime children until invoked. An omitted
`skills:` list inherits, and `skills: []` clears the inherited assignments.
Discovered and host-supplied skills follow the same rule. A startup capability
override can disable an assigned skill. Enabling a skill outside the resolved list
is a configuration error.

`session.policy` is a ceiling for all agents. An agent's `policy` can restrict it
further. Each category has `allow` and `deny`: omitted `allow` adds no restriction;
`allow: []` permits nothing; denial wins. Implicit defaults are filtered by policy,
and explicitly enabling a forbidden capability fails. Capability policy does not
sandbox Bash, the filesystem, or networking.

Use `Session.Definition()` for reusable registered recipes, `EffectiveDefinition()`
for enabled configuration, and `Capabilities()` for independently owned selection
maps. Per-agent updates do not reconfigure siblings or existing children.

## Runtime updates

```go
operation, err := code.ApplyAgentConfig(ctx, session, recipe.AgentConfigUpdate{
    Capabilities: capability.Update{Tools: map[string]bool{"bash": false}},
}, bindings)
if err != nil { return err }
_, err = operation.Wait(ctx)
```

Unknown names and forbidden enables fail atomically. Omitted map entries remain
unchanged; false disables without unregistering. List selections replace the
selection for their category while retaining its catalog. An SDK host can still
replace implementation catalogs explicitly through `AgentUpdate`.

Idle configuration-only updates apply without a task or inference; their handle
returns a nil consuming task. Active default updates apply between complete turns.
Current foreground batches and admitted background work retain their captured
configuration. Canceling a wait does not retract an accepted update.

Models are complete replacements: supply the client name and model ID, plus any desired
options and limits. `ModelDefinition.Options` accepts the selected adapter's Go
`Options` value or pointer. The YAML adapter strictly decodes `model.options`
through the compiled provider's option factory. Client switches do not transfer
previous options. Callbacks and credentials remain host-owned.

Startup `Compaction` fields are inherited overrides. Runtime changes use
`ReplaceCompaction`, an explicit complete replacement resolved from defaults;
`ApplyAgentConfig` rejects startup-style partial compaction overrides. This avoids
silently resetting omitted settings hidden inside an existing callback.

Working directory, transcript destination, credential sources, sandbox backend,
broker, `session.queue_limits`, `session.work_queue`, and session policy are
construction-time settings.
`Session.SetWorkLimits` changes admission limits without canceling existing work.

## Embed Code in Go

Bind the typed configuration before creating the SDK session. Binding performs no inference. The complete program shows how to supply a model client and host options.

[Read the runnable Go example](../../../../examples/harness/main.go).

<!-- go:example -->

[Code binding types](../../../../../code/config.go).

## Workflow inputs

A workflow declares named inputs. A `null` value marks an input as required. Other
JSON-compatible values are defaults. The CLI's `-p` flag supplies the
`assignment` input. With `--inputs`, supply `assignment` in only one place.

Step bindings read from `inputs`, completed `steps`, or the `previous` iteration
of the innermost repeat. The first iteration skips bindings from `previous`.
Agent and team steps expose `text` and their configured structured `output`.
Blocks expose child results under `steps`. Nested workflows expose their named
results under `output`. Parallel branches share the same visible inputs and
publish their outcomes when the block joins.

## Start a run from an agent

Enable model-triggered runs explicitly with `--enable-model-runs` on
`zlc serve`, `zlc -p`, `zlc resume`, or a standalone `zlc run --agent`.
Add grants to `.zenloop/config.yaml` using definition names.

```yaml
session:
  model_runs:
    root: [workflow:review]
    agents:
      maintainer: [team:reviewers, workflow:review]
```

The grant identifies the ordinary root or a named agent definition. Standard
tool policy can deny `run_definition` and `run_status`. The process approves
the caller definitions, grants, and target recipes at startup. A changed
caller definition loses dispatch on reload until an operator restarts with
approval. A running process continues to use its approved target recipes.
Model-triggered runs use the project's normal workspace. Team and workflow
participants run their declared composition.

Call `run_definition` with one of `team` or `workflow`, and supply
`assignment` or named `inputs` as required by the target. By default the
tool waits. Set `background: true` to return a `run_id` after admission.
Use `run_status` with that ID to inspect the result, or with `wait: true`
to wait. With no ID, the tool lists the calling agent's runs. Tool deadlines
end a wait while the run continues. Each caller session can have one active
model-triggered run. Closing the session cancels it, including when a
standalone CLI invocation exits. Hosted runs and runs from saved standalone
sessions appear in `zlc runs` with the caller's identity.
