---
layout: ../../../layouts/Docs.astro
title: "Callbacks and events"
---

# Callbacks and events


## Example

Registers one optional OnEvent callback for model, tool, turn, and task progress. The root remains idle after its answer, and Session.WaitClosed observes shutdown after Ctrl-C. Set DeleteOnTaskEnd to true before constructing the session for a disposable root. The function below accepts the caller’s context. Provider effort is configured beside the model ID, and the root definition is passed separately from session-wide configuration. Credentials default to `OPENAI_API_KEY`, read for each request. Set it before running; no keychain fallback is used.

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
		Name:  "reviewer",
		Tools: []tool.Tool{builtin.ReadFile{}},

		Parameters: agentctx.AgentParameters{
			Model:           m,
			DeleteOnTaskEnd: false,
			SystemPrompt:    "Help the user with clear, practical answers.",
		},
	}
	provider, err := tracing.NewProvider(tracing.Config{Processors: []tracing.Processor{progressProcessor{}}})
	if err != nil {
		return err
	}
	session, err := sdk.NewSession(ctx, root, sdk.SessionConfig{Tracing: provider})
	if err != nil {
		return err
	}
	defer session.Close(context.Background())
	err = session.Start("Read README.md and summarize the project.")
	if err != nil {
		return err
	}
	result, err := session.Wait(ctx)
	if err != nil {
		return err
	}
	fmt.Println(result.Text)
	fmt.Println("The agent is idle. Press Ctrl-C to stop the session.")
	return session.WaitClosed(context.Background())
}
```

<details>
<summary>Complete runnable program and setup</summary>

Run from the repository root. These examples use `gpt-6.1-sol` and make real provider requests; model output can vary. The complete program adds imports, Ctrl-C handling, bounded cleanup, and command-line error reporting.

```sh
go run ./examples/docs/progress
```

[Example source](https://github.com/tfukaza/zenloop/blob/main/examples/docs/progress/main.go)

```go
// Command progress demonstrates Zenloop with a real OpenAI model.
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
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/builtin"
	"github.com/tfukaza/zenloop/sdk/tracing"
)

type progressProcessor struct{ tracing.ProcessorBase }

func (progressProcessor) OnEvent(_ context.Context, e tracing.Event) {
	switch e.Kind {
	case tracing.EventModelStart, tracing.EventModelEnd, tracing.EventToolStart, tracing.EventToolEnd, tracing.EventWorkStart, tracing.EventWorkEnd, tracing.EventTurnEnd, tracing.EventTaskEnd:
		fmt.Printf("%s agent=%s task=%s model_call=%.0f tool=%s outcome=%s\n", e.Kind, e.Attributes["agent_id"], e.Attributes["task_id"], e.Measurements["model_call"], e.Attributes["tool"], e.Attributes["outcome"])
	}
}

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
		Name:  "reviewer",
		Tools: []tool.Tool{builtin.ReadFile{}},

		Parameters: agentctx.AgentParameters{
			Model:           m,
			DeleteOnTaskEnd: false,
			SystemPrompt:    "Help the user with clear, practical answers.",
		},
	}
	provider, err := tracing.NewProvider(tracing.Config{Processors: []tracing.Processor{progressProcessor{}}})
	if err != nil {
		return err
	}
	defer func() {
		cleanup, done := context.WithTimeout(context.Background(), 10*time.Second)
		defer done()
		_ = provider.Shutdown(cleanup)
	}()
	session, err := sdk.NewSession(ctx, root, sdk.SessionConfig{Tracing: provider})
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
	err = session.Start("Read README.md and summarize the project.")
	if err != nil {
		return err
	}
	result, err := session.Wait(ctx)
	if err != nil {
		return err
	}
	fmt.Println(result.Text)
	fmt.Println("The agent is idle. Press Ctrl-C to stop the session.")
	return session.WaitClosed(context.Background())
}
func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

```

</details>

Callbacks customize configuration, context preparation, model calls, task boundaries, tool execution, and delivery. Before hooks validate; after hooks observe outcomes. Nil decision hooks permit progress. Hooks run outside state locks, tool hooks can overlap, and OnEvent is serialized per agent. Synchronize shared captures and never wait inside a hook for work that requires that hook to return. Use the optional OnEvent observer for model, tool, work, turn, and task progress. TurnEnd follows foreground results and precedes completion review. Progress callbacks remain nil by default; connection heartbeats belong to web transports.

## Detailed contract and examples

## Callback contracts

Callbacks are optional typed functions, supplied in an agent definition or broker
configuration. Each type is named `…Callback`; default implementations are named
`Default…`. See the runnable [callback example](https://github.com/tfukaza/zenloop/blob/main/examples/callbacks/main.go).

| Category | Return | Meaning |
| --- | --- | --- |
| `BeforeTask`, `BeforeModel`, `BeforeTool`, `BeforeDelivery`, `BeforePublish` | `error` | Nil proceeds; an error rejects the operation. |
| Corresponding `After…` callbacks | Nothing | Observe the outcome without replacing it or undoing effects. |
| `SystemPrompt`, `SystemMetadata`, `FormatDelivery`, tool descriptions | `(string, error)` | Return generated text or fail. |
| `Configure`, `PrepareContext`, `PreparePublish` | `(value, error)` | Return overrides, notices, or outgoing content. |
| `ShouldDeliver`, `ShouldWake` | `(bool, error)` | False defers/suppresses without an SDK failure. |
| `ReviewTaskResult` | `(TaskEndDecision, error)` | Zero permits completion; `Continue: true` asks for another turn. |
| `ManageContext`, `ContextEditCallback` | `error` | Edit through their scoped editor; nil means success. |

A nil prompt callback uses the static prompt. Nil metadata selects
`DefaultSystemMetadata`; nil delivery policy permits delivery/wakeup and nil
formatting selects `DefaultFormatDelivery`. Empty prompt/description output
suppresses that text, while delivery formatting must be nonempty. Nil before,
and after hook lists do nothing. Nil task review permits completion.

Agent `BeforeTask`, `BeforeModel`, `BeforeTool`, `BeforeDelivery`, their
corresponding `After…` hooks are typed callback slices. Each list
runs synchronously in declaration order; the first before-hook error rejects the
operation and skips remaining before hooks. All after hooks observe the final
outcome. Nil entries are invalid. Each hook receives independent mutable payload
snapshots. Other agent callbacks and broker callbacks remain single functions.
Define lists in Go before constructing the session; plugins can append their
hooks while assembling the definition. Retained and returned lists are copied,
while closures and their captured application state remain shared.

## Identity and ownership

Agent contexts embed `context.Context` and contain an owned `Agent` snapshot.
`TaskID` is empty outside a task. `ModelCall` is a one-based primary call index.
Tool hook contexts include `CallID`, `ToolName`, business `Arguments`, and a
`WorkID` for background execution. Outcome contexts expose `Err`; use
`ctx.Context.Err()` to inspect cancellation where that field shadows the method.

Agent metadata, usage, and mutable tool-hook inputs are owned snapshots.
Conversation messages, requests, schemas, and native replay are immutable views;
explicit `Input()` builders create editable construction values. Model/tool
implementations and callback captures remain shared and application-owned.
Editors expire when their callback returns.
Callbacks run outside state locks, must honor cancellation, and must not panic.
Shared state needs application synchronization. Tool hooks may run concurrently.
Tracing processors observe diagnostics independently of behavior callbacks; their notifications may overlap across operations.

Do not synchronously wait for your own task, work, delivery reservation, or
owning session shutdown from its callback. Before/after hooks are synchronous;
completion includes after-hook execution. Final hooks run even with a canceled
context. Callback errors identify the stage and preserve local error identity.

## Lifecycle boundaries

A callback pair is captured together at task admission, model-turn resolution,
validated tool admission, or delivery reservation. Reconfiguration affects future
operations; an in-flight operation keeps its original closing callback. Every
entered phase runs its configured after-hook list, including before rejection.
Validation failures before phase admission do not manufacture lifecycle events.

- Task hooks surround admitted task execution. Idle delivery can precede
  `BeforeTask`. `AfterTask` gets the frozen result/status/error; the task stays
  busy and its wait handle stays incomplete until observation finishes.
- Model hooks surround primary generation using the final prepared request.
  `AfterModel.Invoked` distinguishes a rejected request from a provider call.
  It observes provider/protocol errors, not later transcript persistence or
  task-completion decisions. Valid refusal/output-limit stop reasons remain in
  the response; the task handles their meaning afterward.
- Tool hooks surround actual execution after schema/preparation checks.
  `AfterTool` gets owned output and the normalized execution error. Foreground,
  model-launched background, and directly started background tools share this
  path. A background launch receipt is not execution completion. Unknown tools
  and invalid arguments remain ordinary tool feedback without execution hooks.
- Delivery runs `BeforeDelivery`, idle-only `ShouldWake`, `ShouldDeliver`, and
  `FormatDelivery`, then saves history and acknowledges the broker before
  `AfterDelivery`. Its disposition distinguishes delivery, deferral, suppression,
  and failure. `SavedMessages > 0` with an error means history was saved but
  broker finalization failed; retry remains fenced to prevent duplication.

Direct calls to models/tools, auxiliary compaction inference, and nested tool
implementation calls do not automatically create additional SDK lifecycle hooks.

## Progress for persistent hosts

Supply a native tracing provider through `SessionConfig.Tracing`. It is inherited
by child sessions and remains application-owned. The authoritative event catalog
is exported by `sdk/tracing`; processors observe trace/span start/end and native
diagnostic events. See [tracing and telemetry](/docs/advanced/tracing/) for JSON recording,
OpenTelemetry export, content controls, and custom processors.

```go
traces, err := tracing.NewProvider(tracing.Config{
    Processors: []tracing.Processor{jsontrace.NewProcessor(os.Stderr)},
})
if err != nil { return err }
session, err := sdk.NewSession(ctx, root, sdk.SessionConfig{Tracing: traces})
```

Register processors before creating sessions. Close borrowing sessions before
flushing and shutting down the provider. Processors do not change runtime behavior
and their failures cannot veto work. A background launch receipt can precede actual
execution completion; the tool implementation span stays open until execution ends.

`AfterTask` remains useful for a detailed task result. `Session.Subscribe` instead
coalesces committed-state changes for snapshot refresh; it is not a progress log.

## Configuration and broker boundaries

All agent callbacks, including delivery decisions and formatting, can be replaced
or removed individually through `AgentCallbacksUpdate`. An omitted pointer
preserves the field. For hook lists, a supplied list replaces the entire list and
a supplied empty list clears it. For single callbacks, a pointer to a nil function
removes it. `Configure` is a
per-turn override and cannot replace itself or task/delivery-scoped hooks. Use
`Session.Update` for those changes. Session delivery limits and the global idle
wakeup disable switch remain construction-time settings.

`ReviewTaskResult` runs after pending work has drained. Its `Feedback` applies
only when `Continue` is true and becomes next-request-only system guidance.
It can queue work but cannot wait for that work from inside the callback.

Broker callbacks remain broker policy. Embedded messaging invokes them locally;
Garden invokes them in the service. They receive broker identities, not SDK agent
objects. Authorized publication enters the lifecycle, then runs `PreparePublish`,
final validation/default urgency resolution, `BeforePublish`, commit, and
`AfterPublish`. The closing observer sees preparation and commit failures too.
Invalid/unauthorized input and cached IPC replay do not repeat this phase.
Observers are not durable subscriptions and carry no crash-recovery guarantee.
Remote custom handler error identity is retained locally; the service sees text.

`ResolveModel` in the coding harness constructs/selects models during loading or
reload. Its `(context.Context, ModelDefinition)` input is intentional: no runtime
agent necessarily exists. Credential sources and required tool handlers likewise
remain separate interfaces rather than optional lifecycle hooks.

Measured costs and reproduction commands are in the
[callback and scheduler measurements](https://github.com/tfukaza/zenloop/blob/main/docs/callback-performance.md).

## Scheduling

Idle-delivery work has one transient worker per eligible agent, registered with
both agent and session ownership. A blocked callback cannot hold the session
coordinator. Notifications are coalesced, and each agent retains an exclusive
reservation until delivery finishes. Deferred work is reconsidered on a new
arrival, an eligible task boundary, or an explicit delivery check; no polling or
permanent idle worker is introduced. Deletion and shutdown join owned workers.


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
- [Runtime configuration and capability policy](/docs/sdk/configuration/)
- [Context management and compaction](/docs/sdk/context/)
- [Structured results](/docs/sdk/results/)
- [Workspaces, identities, and credentials](/docs/sdk/resources/)
- [Messaging interfaces and delivery](/docs/sdk/messaging/)
- [SDK package and API index](/docs/sdk/api/)
- [Native decision models](/docs/decisions/)
- [Image input](/docs/images/)

