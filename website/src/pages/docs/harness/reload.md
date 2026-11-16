---
layout: ../../../layouts/Docs.astro
title: "Reloading and live configuration"
---

# Reloading and live configuration


## Example

Applies a system-prompt update and waits for it before starting a task. The function below accepts the caller’s context. Provider effort is configured beside the model ID, and the root definition is passed separately from session-wide configuration. Credentials default to `OPENAI_API_KEY`, read for each request. Set it before running; no keychain fallback is used.

```go
func example(ctx context.Context) error {
	client, err := openai.NewClient(openai.ClientConfig{})
	if err != nil {
		return err
	}
	clients, err := model.NewClientSet(map[string]model.Client{"openai": client})
	if err != nil {
		return err
	}
	m, err := clients.Select("openai", openai.ModelConfig{Model: "gpt-6.1-sol", ReasoningEffort: "high"})
	if err != nil {
		return err
	}

	root := &sdk.Agent{Clients: clients,
		Name: "assistant",
		Parameters: agentctx.AgentParameters{
			Model:        m,
			SystemPrompt: "Help the user with clear, practical answers.",
		},
	}
	session, err := sdk.NewSession(ctx, root, sdk.SessionConfig{})
	if err != nil {
		return err
	}
	defer session.Close(context.Background())
	prompt := "Answer in short numbered lists."
	operation, err := session.Update(ctx, sdk.AgentUpdate{Parameters: sdk.AgentParametersUpdate{SystemPrompt: &prompt}})
	if err != nil {
		return err
	}
	if _, err := operation.Wait(ctx); err != nil {
		return err
	}
	err = session.Start("List three checks before publishing documentation.")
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
go run ./examples/docs/update
```

[Example source](https://github.com/tfukaza/zenloop/blob/main/examples/docs/update/main.go)

```go
// Command update demonstrates Zenloop with a real OpenAI model.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
)

func run() error {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	client, err := openai.NewClient(openai.ClientConfig{})
	if err != nil {
		return err
	}
	clients, err := model.NewClientSet(map[string]model.Client{"openai": client})
	if err != nil {
		return err
	}
	m, err := clients.Select("openai", openai.ModelConfig{Model: "gpt-6.1-sol", ReasoningEffort: "high"})
	if err != nil {
		return err
	}

	root := &sdk.Agent{Clients: clients,
		Name: "assistant",
		Parameters: agentctx.AgentParameters{
			Model:        m,
			SystemPrompt: "Help the user with clear, practical answers.",
		},
	}
	session, err := sdk.NewSession(ctx, root, sdk.SessionConfig{})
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
	prompt := "Answer in short numbered lists."
	operation, err := session.Update(ctx, sdk.AgentUpdate{Parameters: sdk.AgentParametersUpdate{SystemPrompt: &prompt}})
	if err != nil {
		return err
	}
	if _, err := operation.Wait(ctx); err != nil {
		return err
	}
	err = session.Start("List three checks before publishing documentation.")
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

Catalog refresh and runtime updates serve different purposes. Refresh reconciles discovered metadata; updates change an agent's effective settings. Host-owned recipes must be preserved, and existing children do not automatically inherit later parent changes. Inspect effective definitions and capabilities when diagnosing why a tool or subagent is unavailable.

## Detailed contract and examples

## Refreshing skills and subagents

Root-file examples containing agent settings belong under `root:` (or `defaults:`
when inherited by children). Subagent Markdown frontmatter remains unwrapped.
See [configuration APIs](/docs/harness/embedding/) for the complete document format.

`refresh_catalogs` lets the invoking agent select file-based subagents and skills
written or edited during a session. It is optional and always runs in the
foreground. It queues an update without waiting for its own active task.

## Configuration

Enable it in `.agent/config.yaml`, or a subagent's YAML frontmatter:

```yaml
tools: [read, write, refresh_catalogs, wait_agent]
```

It is not part of the default tool set. Each file-defined child chooses or inherits
its own tools as usual. Files use the existing formats:

- `.agent/subagent/NAME.md`: YAML frontmatter and a Markdown system prompt.
- `.agent/skills/NAME/SKILL.md`: skill metadata followed by on-demand instructions.

SDK applications can register the same tool without loading the root from YAML:

```go
definition := &sdk.Agent{
    Name: "coder",
    Parameters: agentctx.AgentParameters{Model: client},
    Tools: []tool.Tool{
        builtin.ReadFile{},
        builtin.WriteFile{},
        codeyaml.RefreshCatalogsTool(codeyaml.SessionConfig{
            ResolveModel: selectChildModel,
        }),
    },
}
```

Use `sdk.NewSession` with that definition as `Root` and the desired `WorkingDir`.
`selectChildModel` has the existing `code.ResolveModelCallback` signature; omit it to use
compiled provider adapters. The tool borrows the session filesystem and retains
the host's model selector, credential sources, shell environment selection, and
sandbox. Constructing it performs no discovery or inference.

## Tool arguments

```json
{
  "subagents": ["reviewer", "researcher"],
  "skills": ["go-conventions"],
  "urgency": "urgent"
}
```

At least one catalog list is required. Omitted lists preserve their current
selection; supplied lists replace the file-based selection; `[]` clears it.
Names must be unique and resolve through the fixed discovery directories. Null
lists, unknown arguments, malformed definitions, and missing references fail.
Both supplied catalogs form one atomic configuration update.

Compiled subagent references are preserved, and selecting a conflicting file name
is an error. `Agent.CatalogKey` identifies catalog-managed recipes; its
empty default identifies host-owned definitions. The harness assigns a content
identity from effective file settings, including prompts and tool selections.
Host code replacing a file recipe with a compiled one should leave this field empty.

The invoking agent's model, prompt, output schema, ordinary tools, callbacks, and
limits stay unchanged. Newly loaded child recipes use the current file baseline
and their own overrides. Existing child instances keep their configuration and
history. Skill instructions remain file-based and load on demand; an updated
skill notice reflects metadata changes, not a comparison of instruction bodies.

A skill-only refresh does not inspect agent definitions. A subagent-only refresh
loads skill metadata only if the selected definition graph references skills.
Discovery uses the session-owned filesystem and its path containment rules.

## Application and feedback

The tool acknowledges admission:

```json
{"status":"queued","urgency":"urgent"}
```

`urgent` applies after the complete current tool batch, before the next model
request. `normal`, the default, waits until the agent attempts task completion.
Applying the update continues that task so the agent can use the new catalog.
Urgency never interrupts a model request or already-running tools or agents.

After successful application, the next model request receives a temporary notice:

```xml
<catalog-update>
<subagent action="added">reviewer</subagent>
<skill action="removed">old-guidelines</skill>
<skill action="updated">go-conventions</skill>
</catalog-update>
```

The SDK computes differences against the catalog at application time and escapes
names as XML text. An unchanged refresh reports no catalog changes. Notices are
consumed when the model request is dispatched; they do not enter conversation
history or the archived transcript. Preflight failures do not consume them.

Discovery and admission errors return ordinary tool-error feedback. If an admitted
update is later rejected, for example due to a conflicting configuration queued
earlier, the tool opts into a one-request `<configuration-update-error>` notice.
The previous configuration stays active and no success notice is generated.

See [runtime operations](/docs/sdk/configuration/) for SDK configuration urgency
and operation-handle semantics.


## API reference

[Exported types, fields, functions, and methods](/docs/reference/code/yaml/).


## Continue reading

- [Run your first coding task](/docs/harness/first-task/)
- [Embed the coding harness in Go](/docs/harness/embedding/)
- [Configuration and the .agent layout](/docs/harness/configuration/)
- [Built-in coding tools](/docs/harness/tools/)
- [Command execution and sandboxing](/docs/harness/sandbox/)
- [CLI command reference](/docs/harness/cli/)
- [Credentials and deployment](/docs/harness/deployment/)
- [Harness API index and troubleshooting](/docs/harness/api/)

