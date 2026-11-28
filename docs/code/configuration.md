# Code project configuration

Configuration separates session settings, inherited defaults, and root overrides. Supplied lists replace inherited lists while nested model and limit fields merge. Pointers distinguish omission from explicit values. Agent Markdown bodies provide child prompts. Code discovers skill files separately. The YAML loader validates the project's `.zenloop` configuration before model execution.

For a runnable Go example, see [Embed the coding harness in Go](embedding.md).

The typed Go harness binds configuration supplied as Go values. The CLI uses
`code/yaml` to load project files. A separate Code server hosts the HTTP API used by
the browser workspace. [Code sessions](architecture/sessions.md)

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

### OpenRouter routing

OpenRouter is available as `openrouter` in default builds and through the
`zenloop_openrouter` provider build tag. Set `OPENROUTER_API_KEY` before running.
For example, `.zenloop/config.yaml` can select an OpenRouter model and routing policy:

```yaml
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

Alternatively, load the fixed `.zenloop` layout explicitly:

```go
import codeyaml "github.com/tfukaza/zenloop/code/yaml"

configuration, err := codeyaml.Load(ctx, directory)
if err != nil { return err }
setup, err := code.BindSession(ctx, configuration, bindings)
```

The adapter also supplies `LoadSession`, `NewSession`, `LoadClientDefinitions`,
and `LoadCompaction`. Reload through the invoking agent’s
`Session.Reload`, `ReloadSkills`, or `ReloadDocs` methods; see [reloads](../sdk/catalog-refresh.md).
The CLI invokes the adapter before execution. Binding and construction make no
model requests. API configuration never rewrites files automatically.

The root YAML format is:

```yaml
session:
  work_limits:
    max_background_tools: 2
    max_subagent_tasks: 4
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

Agent Markdown frontmatter still contains per-agent overrides, and its body is
the agent prompt. The loader discovers `.zenloop/agents/*.md` and
`.agents/skills/*/SKILL.md`. The former flat root YAML format is not accepted.

Move existing Zenloop projects to the new layout before starting the CLI or
backend. Move `.agent/config.yaml` to `.zenloop/config.yaml`, Markdown agent
definitions from `.agent/subagent/` to `.zenloop/agents/`, project documents to
`.zenloop/docs/`, and skills from `.agent/skills/` to `.agents/skills/`.

Each YAML agent definition in `.zenloop/agents/` declares `version: 1`,
`kind: Agent`, and a unique `name` along with agent settings such as
`description` and `system_prompt`. The directory also accepts Markdown agents
with YAML frontmatter and a prompt body.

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
    Capabilities: sdk.CapabilityUpdate{Tools: map[string]bool{"bash": false}},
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

Models are complete replacements: supply provider and ID, plus any desired
options and limits. `ModelDefinition.Options` accepts the selected adapter's Go
`Options` value or pointer. The YAML adapter strictly decodes `model.options`
through the compiled provider's option factory. Client switches do not transfer
previous options. Callbacks and credentials remain host-owned.

Startup `Compaction` fields are inherited overrides. Runtime changes use
`ReplaceCompaction`, an explicit complete replacement resolved from defaults;
`ApplyAgentConfig` rejects startup-style partial compaction overrides. This avoids
silently resetting omitted settings hidden inside an existing callback.

Working directory, transcript destination, credential sources, sandbox backend,
broker, queue/delivery settings, and session policy are construction-time settings.
`Session.SetWorkLimits` changes admission limits without canceling existing work.
