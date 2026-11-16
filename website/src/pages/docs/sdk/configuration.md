---
layout: ../../../layouts/Docs.astro
title: "Runtime configuration and capability policy"
---

# Runtime configuration and capability policy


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

Catalogs retain available implementations; capabilities select what is enabled. Session policy is a ceiling and agent policy can narrow it. Denial wins; an omitted allow list adds no restriction while an explicitly empty list permits nothing. Explicitly enabling a forbidden capability fails. Capability policy does not provide filesystem or process isolation. Update runtime objects rather than mutating source definitions.

## Detailed contract and examples

## Tasks, turns, and runtime operations

Status: operation queues, the Task API, and managed background execution are
implemented. See [background work](/docs/sdk/background/) for child spawning, tool
policies, controls, ownership, and automatic completion delivery.

A **turn** consists of one LLM call, its response, and the complete tool batch
requested by that response, if any. A **task** is a series of turns until the agent
declares completion, its queues are empty, and its completion hook allows it. Failure or cancellation can terminate a task earlier.

`Session.Start` returns an admission error. `Session.Wait` waits for the target
conversation and its subtree to settle and returns its latest result. The wait
context limits only that caller. Task records remain available for inspecting or
canceling a specific assignment. Each conversation allows one active task; use
`Session.Submit` to send input while busy. Queued work consumed at completion
boundaries is included before the conversation settles, even without a hook.

## Operation admission and consumption

Each agent has one bounded operation mailbox, with urgent and normal lanes.
FIFO is preserved within each lane. Urgent input may overtake normal operations.

| Payload | Urgency | Eligible boundary |
| --- | --- | --- |
| Message | Supplied; defaults to urgent | Between turns if urgent; at a completion attempt if normal |
| Configuration patch, including model and catalogs | Supplied; defaults to urgent | Between turns if urgent; at a completion attempt if normal |
| Background tool/agent completion | Always normal | At a completion attempt |

All accepted operations request processing. Configuration-only operations on an idle
agent apply without creating a task or invoking a model. User input and background
results may independently start tasks. An active task consumes urgent
messages and configuration updates before its next model call, after recording its complete foreground tool
batch. A successful tool-free response opens a boundary for all lanes and broker
input. Applied work continues the same task without invoking the end hook. Bounded
backlogs span subsequent completion attempts; invalid-only batches are rejected
without inference before checking for more work. An update with `NotifyOnError`
opts into request-only failure feedback and continues the task to report rejection. There is no polling or timer-based retry.

For agents with an [output schema](/docs/sdk/results/), a valid `submit_result`
call also opens this completion boundary after its tool acknowledgement. It must
pass the same queue and completion-hook checks before becoming the final answer.
Tool-free text still processes queued operations, but cannot finish a structured
task.

```go
text := "Please inspect the new failure."
op, err := session.Submit(ctx, sdk.Operation{Message: &text})
if err != nil { return err } // Admission failed; no operation was queued.
_, err = op.Wait(ctx) // Application completed; model work may still be running.
if err != nil { return err }
result, err := session.Wait(ctx)
_ = result
```

`Operation` requires exactly one of `Message`, `Update`, or `Completion`. Caller
inputs are snapshotted before admission returns. Model/tool implementations and
callback captures remain shared under their concurrency contracts. `OperationHandle`
resolves application independently of task success; canceling its wait does not
retract admitted work. Callbacks may enqueue work but must not wait for it.

`SessionConfig.QueueLimits` bounds pending operation count, text bytes, and batch
count. Defaults are 256 pending operations, 4 MiB pending content, and 32 operations
per boundary. Content bytes include message and completion text/identity;
configuration graphs are bounded by operation count and existing validation, not
by a claim of exact heap accounting. Overflow returns `messaging.ErrFull` without
admission. Queue limits and broker binding are fixed at construction.

## Baseline configuration and turn overrides

`Session.Update` queues an urgent `AgentUpdate` and returns an operation handle. Changes
apply before the next `Configure` callback at an eligible boundary. A brief retained
system notice records successful configuration application as user-role input.

```go
limit := 8
op, err := session.Update(ctx, sdk.AgentUpdate{
    Parameters: sdk.AgentParametersUpdate{MaxConcurrentTools: &limit},
})
if err != nil { return err }
task, err := op.Wait(ctx)
_ = task
```

Nil patch pointers preserve fields. Supplied lists replace selections, including
empty lists; explicit zero execution parameters select constructor defaults.
Disjoint patches merge against the baseline in application order. Invalid patches
publish nothing, fail their handles, and do not prevent later valid operations.
An invalid-only batch performs no inference. Transcript/history failures fail the
task and resolve every affected handle.

Skill catalog changes update available metadata; instruction bodies still load
through `load_skill`. Subagent catalog changes update recipes for future children;
existing children retain their configuration. Catalog changes never launch work.

`AgentCallbacks.Configure` remains a per-turn override using the same patch type.
It does not mutate the baseline. Task/delivery callback changes and replacement of
`Configure` itself require `Session.Update`; returning them as a turn patch is an error.
Queue consumption precedes `Configure`, context
preparation, prompt composition, and request freezing. One effective configuration
supplies the entire model call and its resulting tool batch. Context editing stays
inside exclusive idle editing and `PrepareContext` scopes, outside the mailbox.

The optional `code/yaml` reload adapter parses harness files and queues a root update, returning
an operation handle. Go callbacks survive reload. Supply the same Go overrides and
compiled helpers on reload. Filesystem, transcript, identity, queue limits, and
broker resources are not replaced by a configuration patch.

## Task completion gate

`AgentCallbacks.ReviewTaskResult` runs after a valid text completion or structured
submission is retained and queue processing finds no work. An absent callback or a zero `TaskEndDecision` allows completion.
`Continue: true` requests another turn, including when `Feedback` is empty. Errors fail the task and preserve their identity. Failures, cancellation,
refusals, output limits, and invalid responses bypass the gate.

```go
root.Callbacks.ReviewTaskResult = func(ctx sdk.TaskEndContext) (sdk.TaskEndDecision, error) {
    if moreWorkNeeded(ctx.Messages) {
        text := "Check the remaining requirements before finishing."
        return sdk.TaskEndDecision{Continue: true, Feedback: text}, nil
    }
    return sdk.TaskEndDecision{}, nil
}
```

`TaskEndContext` supplies independent agent, history, and candidate-result snapshots
with the task context and ID. Opaque provider replay stays immutable and shared.
Callbacks execute without state locks and may submit work but must not wait on it.
Queues are checked again afterward: work arriving during the callback continues
this task. Input arriving after the final empty check is scheduled subsequently.

Denial text is appended to the next request's native system guidance in a
`<task-continuation>` section, before request freezing and token counting. It is
consumed for that request only, is absent from retained history and transcripts,
and does not replace ordinary system guidance. All normal turn callbacks still run.

Continuations retain the same task identity, cancellation context, accumulated
statistics, and model-call budget. Updated limits take effect normally; the budget
is never reset by continuation. Candidate assistant responses remain in history,
but only accepted completion supplies `TaskResult.Text` and, for structured
agents, `TaskResult.Output`. `TaskEnd` is the final
observation event, emitted once on actual completion, failure, or cancellation;
work submitted from that observer belongs to a subsequent task.

## Broker and background integration

Set `SessionConfig.Messaging` to a host-owned broker to register the root inbox.
`Agent.Inbox` exposes its routing identity. Coalesced non-consuming notifications
wake the scheduler; actual consumption happens at an eligible boundary. Sender,
message identity, destination, and body enter retained history before consumption
is acknowledged. Failed insertion retains broker messages. Closing the session
unregisters its inbox while leaving the shared broker open. `SchedulingFailed`
events expose readiness errors. Independent sources have no total ordering across
one another; each source and urgency lane preserves its ordering.

`SessionConfig.Delivery` adds construction-time idle wake controls and separate
body/rendered/count limits. Per-agent `AgentCallbacks` customize whole-batch
policy, formatting and wake decisions. `Agent.DeliverPending`
commits one idle batch without inference; selected messaging tools bind to the
executing agent. See [delivery and tool contracts](/docs/sdk/messaging/#sdk-delivery-and-configuration).

Host producers can submit `BackgroundCompletion{Kind, ID, Text}` through the
normal operation lane. They retain their result if admission fails, and that lane
waits for a completion attempt while a task is active. This operation API does not own the underlying work.

SDK-managed background tools and child tasks use a dedicated retained completion
path. Their launch call returns a handle in its original tool-response batch; the
eventual result is delivered once at a safe history boundary. Active agents see
it before a later model request, while idle agents automatically continue. The
request-only active-work reminder is independently refreshed and never persisted.
`builtin.BackgroundTools()` bundles the optional wait/list/cancel controls.

Cancellation and shutdown are immediate controls. Shutdown resolves pending local
handles and joins owned tasks, scheduling, and editing before closing resources.
Failed agents do not restart automatically. Explicit task cancellation suppresses
automatic continuation until a new explicit start validates the history. Messages still in the broker
remain inspectable until registration teardown. No restart recovery is provided.

Model adapters preserve immutable source history and project it for the destination
model when replay is incompatible. Prompt/tool changes can still violate native
provider signature restrictions; provider errors propagate rather than silently
removing proof. Generation and counting use the same destination projection.

## Choosing configuration update urgency

`Session.Update(ctx, patch)` defaults to urgent delivery between complete turns. Use `Session.Submit` to select
an explicit priority for any configuration patch:

```go
patch := sdk.AgentUpdate{
    Parameters: sdk.AgentParametersUpdate{Model: &nextModel},
}
op, err := agent.Submit(ctx, sdk.Operation{
    Update: &patch,
    Urgency: messaging.Urgent,
})
```

An urgent update never interrupts the current model request or foreground tool
batch. All calls in that batch use captured configuration and their results enter
history before the update becomes eligible. FIFO holds within each priority;
urgent operations can overtake normal ones. A later-applied replacement controls
fields touched by both patches. The current turn's callbacks also remain captured.
Already-running background work retains its captured configuration.

A configuration-only update applies without inference on an idle agent at either priority.
Its successful operation handle returns a nil consuming task. Normal
updates apply at a completion attempt, continue the same task, and require a fresh
answer or structured submission before the task finishes. `OperationHandle.Wait`
reports application, not inference completion; its wait context does not retract
admitted work. The optional `code/yaml` reload adapter uses the same configuration APIs.

Catalog updates emit one-request reminders describing the committed changes.
They do not enter history or the archived transcript. `NotifyOnError: true` on an
update requests a transient `<configuration-update-error>` notice if application
fails; the handle still returns the validation error and the old configuration
remains active. It cannot be used with message or completion operations.
See [catalog refresh](/docs/harness/reload/) for the agent-facing tool.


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
- [Context management and compaction](/docs/sdk/context/)
- [Structured results](/docs/sdk/results/)
- [Workspaces, identities, and credentials](/docs/sdk/resources/)
- [Messaging interfaces and delivery](/docs/sdk/messaging/)
- [SDK package and API index](/docs/sdk/api/)

