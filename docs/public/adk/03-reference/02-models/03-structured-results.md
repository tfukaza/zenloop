---
slug: sdk/results
api: sdk
aliases:
  - structured-results
---

# Structured results

OutputSchema requires an object-root schema and changes completion to validated submit_result output. Construction snapshots the schema. Applications should consume the validated task result rather than parse arbitrary assistant prose. Tool output schemas describe individual tool results; they do not replace the task completion contract.

## Result APIs

| API or setting | Behavior |
| --- | --- |
| `Agent.OutputSchema` | Sets the object-root schema the ADK uses to validate final output. |
| `submit_result` | Lets the model submit the final JSON object. |
| `SessionResult.Output` | Contains validated JSON on success. `SessionResult.Text` contains the same compact JSON. |
| `output_schema` in Code | Configures the schema on a project agent. |

Agents return ordinary text unless their definition supplies `OutputSchema`.
Structured agents receive an SDK-owned `submit_result` tool. Its arguments are
the final result object; ordinary assistant text remains commentary. A successful
task returns the validated object in `SessionResult.Output` as `json.RawMessage`,
with identical compact JSON in `SessionResult.Text` for text consumers.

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

Set `output_schema` in `.zenloop/config.yaml` for the root agent:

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

Go callers can set `recipe.AgentConfigUpdate.OutputSchema` to a pointer to a schema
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

`Session.Wait` returns independently owned result bytes on each call. Mutating
`Output`, a schema supplied to construction or updates, or a schema returned by
`Session.Definition` does not change retained state. JSON numbers retain their
precision. Adding a raw JSON slice means `SessionResult` is no longer comparable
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

## Request a structured result

Set `OPENAI_API_KEY` and run from the repository root. The example starts an agent with a JSON schema and reads the validated output from the completed task.

```sh
go run ./sdk/examples/structured
```

[Example source](../../../../../sdk/examples/structured/main.go).
