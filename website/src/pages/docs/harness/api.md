---
layout: ../../../layouts/Docs.astro
title: "Harness API index and troubleshooting"
---

# Harness API index and troubleshooting


## Example

Binds typed harness configuration to a real model and constructs an SDK session. The function below accepts the caller’s context. Provider effort is configured beside the model ID, and the root definition is passed separately from session-wide configuration. Credentials default to `OPENAI_API_KEY`, read for each request. Set it before running; no keychain fallback is used.

```go
func example(ctx context.Context) error {
	client, err := openai.NewClient(openai.ClientConfig{})
	if err != nil {
		return err
	}
	m, err := client.SelectModel(openai.ModelConfig{Model: "gpt-6.1-sol", ReasoningEffort: "high"})
	if err != nil {
		return err
	}

	setup, err := code.BindSession(ctx, code.Config{}, code.Bindings{Model: m})
	if err != nil {
		return err
	}
	session, err := sdk.NewSession(ctx, setup.Root, setup.Config)
	if err != nil {
		return err
	}
	defer session.Close(context.Background())

	err = session.Start("Suggest three steps for reviewing a small Go project.")
	if err != nil {
		return err
	}
	result, err := session.Wait(ctx)
	if err != nil {
		return err
	}
	fmt.Println(result.Text)

	return nil
}
```

<details>
<summary>Complete runnable program and setup</summary>

Run from the repository root. These examples use `gpt-6.1-sol` and make real provider requests; model output can vary. The complete program adds imports, Ctrl-C handling, bounded cleanup, and command-line error reporting.

```sh
go run ./examples/docs/harness
```

[Example source](https://github.com/tfukaza/zenloop/blob/main/examples/docs/harness/main.go)

```go
// Command harness demonstrates Zenloop with a real OpenAI model.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"time"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
)

func run() error {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	client, err := openai.NewClient(openai.ClientConfig{})
	if err != nil {
		return err
	}
	m, err := client.SelectModel(openai.ModelConfig{Model: "gpt-6.1-sol", ReasoningEffort: "high"})
	if err != nil {
		return err
	}

	setup, err := code.BindSession(ctx, code.Config{}, code.Bindings{Model: m})
	if err != nil {
		return err
	}
	session, err := sdk.NewSession(ctx, setup.Root, setup.Config)
	if err != nil {
		return err
	}
	defer func() {
		cleanup, done := context.WithTimeout(context.Background(), 10*time.Second)
		defer done()
		if err := session.Close(cleanup); err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
	}()

	err = session.Start("Suggest three steps for reviewing a small Go project.")
	if err != nil {
		return err
	}
	result, err := session.Wait(ctx)
	if err != nil {
		return err
	}
	fmt.Println(result.Text)

	return nil
}
func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

```

</details>

Bind errors usually indicate invalid configuration, unresolved providers, or missing implementations; task errors can instead originate from provider requests and tool execution. Check effective capability policy before treating a missing tool as discovery failure. Verify cwd and absolute paths for filesystem issues. Configuration reload does not rewrite files automatically.

## Detailed contract and examples

## Configuration APIs

The SDK and coding harness accept Go values. They do not accept HTTP requests or
load YAML implicitly. `code/yaml` is the optional file adapter. JSON transport,
the web server, web search/fetch, and browser rendering are deferred.

## Startup

Direct callers assemble `code.Config` and host-owned `code.Bindings`:

```go
configuration := code.Config{
    Root: code.AgentConfigUpdate{
        Model: code.ModelOverrides{Client: new("openai"), ID: new("your-model")},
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

Alternatively, load the fixed `.agent` layout explicitly:

```go
import codeyaml "github.com/tfukaza/zenloop/code/yaml"

configuration, err := codeyaml.Load(ctx, directory)
if err != nil { return err }
setup, err := code.BindSession(ctx, configuration, bindings)
```

The adapter also supplies `LoadSession`, `NewSession`, `LoadClientDefinitions`,
`LoadCompaction`, and `DiscoverSkills`. Reload through the invoking agent’s
`Session.Reload`, `ReloadSkills`, or `ReloadDocs` methods; see [reloads](/docs/harness/reload/).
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

## Capabilities and policy

Registered catalogs retain implementations even when disabled. `tools`, `skills`,
and `subagents` select initial capabilities from those catalogs. Built-in tools,
host-supplied tools, discovered skills, and named agent definitions remain
available for subsequent named selection. Skill bodies load only when requested;
registered agent recipes do not spawn runtime children until invoked.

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
operation, err := code.ApplyAgentConfig(ctx, session, code.AgentConfigUpdate{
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


## API reference

[Exported types, fields, functions, and methods](/docs/reference/code/).

- [`code`](/docs/reference/code/)
- [`code/api`](/docs/reference/code/api/)
- [`code/server`](/docs/reference/code/server/)
- [`code/yaml`](/docs/reference/code/yaml/)

## Continue reading

- [Run your first coding task](/docs/harness/first-task/)
- [Embed the coding harness in Go](/docs/harness/embedding/)
- [Configuration and the .agent layout](/docs/harness/configuration/)
- [Built-in coding tools](/docs/harness/tools/)
- [Command execution and sandboxing](/docs/harness/sandbox/)
- [Reloading and live configuration](/docs/harness/reload/)
- [CLI command reference](/docs/harness/cli/)
- [Credentials and deployment](/docs/harness/deployment/)

