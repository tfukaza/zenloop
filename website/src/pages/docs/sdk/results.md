---
layout: ../../../layouts/Docs.astro
title: "Structured results"
---

# Structured results


## Example

Requests schema-validated completion and prints TaskResult.Output as JSON. The function below accepts the caller’s context. Provider effort is configured beside the model ID, and the root definition is passed separately from session-wide configuration. Credentials default to `OPENAI_API_KEY`, read for each request. Set it before running; no keychain fallback is used.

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
		Name: "planner",
		Parameters: agentctx.AgentParameters{
			Model: m,
		},
		OutputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"summary": map[string]any{
					"type": "string",
				},
			},
			"required": []string{
				"summary",
			},
			"additionalProperties": false,
		},
	}
	session, err := sdk.NewSession(ctx, root, sdk.SessionConfig{})
	if err != nil {
		return err
	}
	defer session.Close(context.Background())
	err = session.Start("Summarize the benefit of compiling documentation examples.")
	if err != nil {
		return err
	}
	result, err := session.Wait(ctx)
	if err != nil {
		return err
	}
	fmt.Println(string(result.Output))

	return nil
}
```

<details>
<summary>Complete runnable program and setup</summary>

Run from the repository root. These examples use `gpt-6.1-sol` and make real provider requests; model output can vary. The complete program adds imports, Ctrl-C handling, bounded cleanup, and command-line error reporting.

```sh
go run ./examples/docs/structured
```

[Example source](https://github.com/tfukaza/zenloop/blob/main/examples/docs/structured/main.go)

```go
// Command structured demonstrates Zenloop with a real OpenAI model.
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
		Name: "planner",
		Parameters: agentctx.AgentParameters{
			Model: m,
		},
		OutputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"summary": map[string]any{
					"type": "string",
				},
			},
			"required": []string{
				"summary",
			},
			"additionalProperties": false,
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
	err = session.Start("Summarize the benefit of compiling documentation examples.")
	if err != nil {
		return err
	}
	result, err := session.Wait(ctx)
	if err != nil {
		return err
	}
	fmt.Println(string(result.Output))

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

OutputSchema requires an object-root schema and changes completion to validated submit_result output. Construction snapshots the schema. Applications should consume the validated task result rather than parse arbitrary assistant prose. Tool output schemas describe individual tool results; they do not replace the task completion contract.

## Detailed contract and examples

## Structured agent results

Root-file examples containing agent settings belong under `root:` (or `defaults:`
when inherited by children). Subagent Markdown frontmatter remains unwrapped.
See [configuration APIs](/docs/harness/embedding/) for the complete document format.

Agents return ordinary text unless their definition supplies `OutputSchema`.
Structured agents receive an SDK-owned `submit_result` tool. Its arguments are
the final result object; ordinary assistant text remains commentary. A successful
task returns the validated object in `TaskResult.Output` as `json.RawMessage`,
with identical compact JSON in `TaskResult.Text` for text consumers.

```go
type Review struct {
	Summary  string   `json:"summary"`
	Findings []string `json:"findings"`
}

schema, err := tool.Schema[Review]()
if err != nil {
	return err
}
definition := &sdk.Agent{
	Name:         "reviewer",
	OutputSchema: schema,
	Parameters:   agentctx.AgentParameters{Model: client},
}
session, err := sdk.NewSession(ctx, definition, sdk.SessionConfig{})
if err != nil {
	return err
}
defer session.Close(context.Background())
err = session.Start("Review the changes.")
if err != nil {
	return err
}
result, err := session.Wait(ctx)
if err != nil {
	return err
}
var review Review
if err := json.Unmarshal(result.Output, &review); err != nil {
	return err
}
```

The example uses `sdk`, `sdk/agentctx`, and `sdk/tool` from
`github.com/tfukaza/zenloop`, plus standard `context` and `encoding/json`.
Explicit schemas are also supported. Schemas must have `type: object` at the
root, use the existing tool validator's JSON Schema contract, and contain no
external schema references. Construction snapshots schemas and validates them
without inference. Empty schemas and non-object roots are errors. Schema validity
does not establish the factual accuracy of generated values.

## Coding harness configuration

Set `output_schema` in `.agent/config.yaml` for the root agent:

```yaml
output_schema:
  type: object
  properties:
    summary:
      type: string
    findings:
      type: array
      items:
        type: string
  required: [summary, findings]
  additionalProperties: false
```

Each file-defined subagent opts in through its own Markdown frontmatter using
the same field. Root schemas and `RootOverrides.OutputSchema` never propagate to
children. Omitted schemas select ordinary text output; YAML `null` is rejected by
the harness's existing configuration rules. Schema maps replace one another
rather than merging properties. `tools: []` still permits the SDK-owned result
tool when a schema is set; it is not a user-selectable built-in tool.

Go callers can set `code.AgentConfigUpdate.OutputSchema` to a pointer to a schema
map. A pointer to a nil map clears a schema inherited from root configuration.
Reloading replaces the root schema, including clearing it when the field is
removed, and rebuilds file-defined children from their own schemas.

## Completion and failure behavior

The agent can call its ordinary tools and emit commentary throughout the task.
The result tool's description callback includes the effective schema on each
request. Construction, runtime updates, and `Configure` overrides rebuild it
from owned schema data. Its native tool parameters remain the validation contract.
To finish, it must call `submit_result` as the only tool call in a response.
Its arguments are the result object directly, with no `result` wrapper.
The name is reserved while structured output is enabled. Submission is always
foreground; it cannot be scheduled as a background operation.

The SDK validates arguments locally and appends a matching tool acknowledgement
before checking completion. An acknowledgement records receipt of a proposal;
it does not promise task completion. Queued work and `ReviewTaskResult` retain their
existing authority. The hook receives both candidate answer fields and owned
snapshots. Rejection or newly processed work requires a fresh submission.

Invalid arguments return tool-error feedback. A submission combined with other
tool calls, including multiple submissions, rejects the whole batch before any
tool executes. Every rejected call receives a matching error result. Tool-free
answers, even valid JSON, request another turn with submission guidance; they
still open a boundary to process queued operations.

All correction turns consume the ordinary `MaxModelCalls` budget. A valid
submission can complete on the final permitted call, with no follow-up inference.
Cancellation, refusal, output truncation, exhausted budgets, and failed completion
checks return existing errors without publishing either answer field. Ordinary
task statistics remain available. Successful structured tasks report stop reason
`complete`; model events retain the provider's actual response diagnostics.

The SDK uses the existing tool wire formats and configured provider strict-tool
options. It does not change provider text-format options automatically or make a
separate formatting call. Provider schema restrictions still apply; incompatible
schemas surface through the existing provider error path.

## Results, updates, and ownership

`Task.Wait` returns independently owned result bytes on each call. Mutating
`Output`, a schema supplied to construction or updates, or a schema returned by
`Session.Definition` does not change retained state. JSON numbers retain their
precision. Adding a raw JSON slice means `TaskResult` is no longer comparable
with Go's `==` operator.

`AgentUpdate.OutputSchema` uses a pointer to distinguish preserving, replacing,
and clearing the schema. A pointer to a nil map restores text mode. `Configure`
can override the schema for a turn; the effective schema that advertised the tool
validates that turn's submission. Applying queued changes invalidates the old
proposal before completion.

CLI text output prints the JSON answer. `--json` includes both `output` and
`text` alongside task statistics. A structured child's completion delivers the
JSON through the existing text notification channel to its parent. Its task
handle also retains the raw structured result. Reasoning, commentary, tool
results, and rejected proposals remain activity or transcript records and are
not concatenated into the final answer.


## API reference

[Exported types, fields, functions, and methods](/docs/reference/sdk/).


## Continue reading

- [Your first SDK agent](/docs/sdk/first-agent/)
- [Define and add tools](/docs/sdk/tool-assistant/)
- [Build a team of agents](/docs/sdk/agent-team/)
- [Sessions, agents, definitions, and tasks](/docs/sdk/runtime/)
- [Lifecycle, scheduling, and cancellation](/docs/sdk/lifecycle/)
- [Models and provider adapters](/docs/sdk/models/)
- [Messages, history, and transcripts](/docs/sdk/history/)
- [Tools and execution](/docs/sdk/tools/)
- [Tool authoring and generation](/docs/sdk/tool-generation/)
- [Skills](/docs/sdk/skills/)
- [Subagents and retained work](/docs/sdk/subagents/)
- [Background work](/docs/sdk/background/)
- [Callbacks and events](/docs/sdk/callbacks/)
- [Runtime configuration and capability policy](/docs/sdk/configuration/)
- [Context management and compaction](/docs/sdk/context/)
- [Workspaces, identities, and credentials](/docs/sdk/resources/)
- [Messaging interfaces and delivery](/docs/sdk/messaging/)
- [SDK package and API index](/docs/sdk/api/)

