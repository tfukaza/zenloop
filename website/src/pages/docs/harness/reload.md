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
	m, err := client.SelectModel(openai.ModelConfig{Model: "gpt-6.1-sol", ReasoningEffort: "high"})
	if err != nil {
		return err
	}

	root := &sdk.Agent{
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

	root := &sdk.Agent{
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

Reload skills, docs, or full configuration for the invoking agent at a safe turn boundary. Existing relatives retain their configuration, and failed reloads preserve the prior snapshot.

## Detailed contract and examples

## Per-agent resource and configuration reloads

Each agent owns its skills and docs catalog. The fixed disk roots are
`.agents/skills/<name>/SKILL.md` and `.zenloop/docs/`, relative to the session working
directory. SDK sessions discover these roots too. Missing roots are valid.

## Go API

```go
operation, err := agent.ReloadSkills(ctx) // This agent's disk skills.
operation, err = agent.ReloadDocs(ctx)   // This agent's disk docs.
operation, err = agent.Reload(ctx)       // Its configuration and both catalogs.
if err != nil { return err }
_, err = operation.Wait(ctx)
```

Reload admission is asynchronous. The handle reports application at a safe turn
boundary; its wait context does not cancel an admitted operation. Tool batches
finish before changes publish. Invalid configuration or resource conflicts leave
the previous configuration and catalogs active.

An application can supply `Agent.Callbacks.ReloadConfig`:

```go
func(ctx context.Context, current *sdk.Agent) (sdk.AgentUpdate, error)
```

The callback receives an owned snapshot outside runtime locks and returns a patch
for that agent. Without a callback, full reload refreshes resource catalogs only.
The Code YAML adapter installs callbacks for the root and file-defined children.
Each child reloads its own source definition. Host overrides and compiled
registrations are retained. Existing relatives and running background work keep
their configuration; updated child recipes apply to future children.

Working directory, client ownership, and session resources do not change on reload.
There is no file watcher. Catalog membership changes on reload; existing disk file
contents are read at access time.

## Optional tools

SDK applications explicitly register `sdk.ReloadSkillsTool()`,
`sdk.ReloadDocsTool()`, or `sdk.ReloadTool()`. Code YAML sessions make these names
available for explicit selection:

```yaml
tools: [read, search, glob, reload_skills, reload_docs, reload]
```

Each accepts `{}` and acknowledges `{"status":"queued"}`. The tool never waits for
its own queued operation. Application failures are reported to the agent, and the
operation handle reports the error to the host.

The former selective catalog-refresh API has been replaced by these operations.
Use capability updates and policies to enable or disable individual registrations.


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

