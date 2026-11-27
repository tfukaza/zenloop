---
layout: ../../../layouts/Docs.astro
title: "Lifecycle, scheduling, and cancellation"
---

# Lifecycle, scheduling, and cancellation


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

Session.Wait returns the conversation’s latest result after its subtree settles. WaitClosed and Done observe completed shutdown. Close requests shutdown and joins cleanup. A wait context limits only that caller’s wait. Root and child sessions have the same API; child shutdown leaves siblings and shared resources alive.

## Detailed contract and examples

## Session lifetime

Root and child conversations use the same `Session` API. Each retains its identity,
configuration, conversation, and task records after successful work. Related
sessions share scheduling, work limits, a filesystem, and messaging resources.
Idle conversations do not poll or invoke the model without work.

```go
if err := session.Start("Review the project."); err != nil {
    return err
}
result, err := session.Wait(ctx)
if err != nil {
    return err
}
fmt.Println(result.Text)

if err := session.Start("Summarize the risks."); err != nil {
    return err
}
_, err = session.Wait(ctx)
return err
```

## Preparing and starting children

`Spawn` prepares child sessions and stores their initial instructions without
calling models. `Start` admits the parent, recursively starts its never-started
prepared descendants, and lets siblings run concurrently. Each parent waits for
its participating children before making its own model call. Completed children
are not restarted, and already running children are joined.

A child's direct `Start` returns `ErrParentNotStarted` until its parent has
successfully started. Afterward, direct follow-ups are allowed while the parent
is healthy and open. Invalid recursive starts fail without partially launching
work. Declared `Agent.Subagents` recipes are choices, not automatically created
conversations.

The model-facing `spawn_agent` tool creates and starts children immediately during
an active parent task. Its completion notifications retain their normal behavior.
See [deterministic orchestration](/docs/advanced/orchestration/) for the host API.

## Task, turn, and session boundaries

A **task** is one assignment. A **turn** is one model call and its foreground tools.
A session can execute multiple tasks over its lifetime. Task records remain
available for task-specific inspection and cancellation; ordinary orchestration
uses the session directly.

| API | Waits for | Requests cancellation? |
| --- | --- | --- |
| `session.Wait(ctx)` | Its subtree settling; returns this conversation's latest result | No |
| `task.Wait(ctx)` | One specific retained assignment | No |
| `session.WaitIdle(ctx)` | Current subtree work settling without returning an answer | No |
| `session.WaitClosed(ctx)` | Subtree shutdown and owned cleanup | No |
| `session.Done()` | A channel closing after shutdown cleanup | No |
| `session.Close(ctx)` | Subtree shutdown and owned cleanup | Yes |

`Wait` leaves the conversation open. Repeated waits return the retained result
until more work completes. An unstarted session returns `ErrNotStarted`. The
barrier covers current work, including child completion delivery and automatic
summaries; later input can start more work. Unrelated siblings do not delay a
child's wait. Child failures are visible in their own results and parent
notifications; a parent's wait reports the parent's outcome.

Wait-context cancellation affects only that waiter and returns no partial result.
Task-specific cancellation pauses automatic continuation until an explicit
`Start`. Failed conversations retain inspection state and reject new starts.

## Closing a subtree

`Cancel` permanently closes admission and requests cancellation without waiting.
`Close` additionally joins cleanup. `WaitClosed` joins the same shutdown without
requesting it. `Done` signals that cleanup has finished. Repeated shutdown waits
return the retained cleanup error. A wait timeout does not stop cleanup.

Closing a child cancels its descendants but leaves its parent, siblings, and
shared resources alive. Closing the root also releases shared runtime resources
after owned work finishes. Host-owned brokers remain open. Backend-context
cancellation starts root shutdown automatically.

```go
// Safe to request from a callback; join shutdown from the host goroutine.
session.Cancel()
return session.WaitClosed(ctx)
```

Never synchronously join shutdown from a tool or callback inside the subtree
being closed. Cleanup must join that execution. Closing preserves conversation
history and task records. Execution errors belong to `Wait` and task results;
cleanup errors belong to `WaitClosed` and `Close`.

## Explicit deletion

`agent.Delete(ctx)` permanently deletes the agent and its descendants. Admission
closes for the whole subtree before cancellation. Deletion cancels and joins tasks,
tools, callbacks, context editors, inbox watchers, and initializing children. It
unregisters inboxes, removes agent-owned transcript files, releases runtime state,
and removes agents from the session roster and lookup. Workspace files remain.

The context limits waiting only. Once deletion is accepted, it continues after a
wait timeout; call `Delete` again to join the same cleanup. Deleted-agent operations reject further work with `sdk.ErrAgentDeleted`.
After root deletion also closes the session, session-scoped admission reports
`ErrSessionClosed`. Identity and deletion status remain
inspectable, while runtime inspection is empty. Previously issued task and tool
handles retain their terminal results. `Session.Tasks()` returns retained task
handles independently of the current agent roster.

Do not synchronously wait for deletion from a callback or tool belonging to the
subtree being deleted: cleanup must join that execution. Deleting the root also requests session shutdown. New session admission fails
with `ErrSessionClosed`; use `Session.WaitClosed` to join deletion and session cleanup.
Deleting a child alone leaves the session alive.

## Automatic deletion

Set `agentctx.AgentParameters.DeleteOnTaskEnd` to `true` for disposable agents.
The setting applies equally to the root and child agents. A disposable root
ends its session when its task ends; a retained root keeps the session alive.
The zero value is `false`. The setting supports runtime parameter updates and
configuration callbacks. The last successfully resolved configuration for a task
controls deletion; its baseline supplies the initial value. Deletion applies after
success, failure, and cancellation, and also deletes descendants still running.

In `.zenloop/config.yaml` or an agent Markdown file's YAML frontmatter:

```yaml
delete_on_task_end: true
```

Agent files inherit the root configuration baseline. An explicit
`delete_on_task_end: false` overrides an inherited `true`. Reloads use the usual
configuration precedence. A surviving parent receives its child's terminal
result once even when the child deletes itself. Deleted parents receive no new
completion messages.

`Task.Wait` waits for the task result, not automatic deletion cleanup.
`Session.WaitIdle` also waits for that cleanup. Cleanup errors are returned by
`Delete`, `Session.WaitIdle`, `Session.WaitClosed`, and `Session.Close`, including errors from automatic
deletion. A successful task result remains successful independently of cleanup.
No expiration timers, restart
recovery, or persistent CLI mode are introduced.


## API reference

[Exported types, fields, functions, and methods](/docs/reference/sdk/work/).


## Continue reading

- [Your first SDK agent](/docs/sdk/first-agent/)
- [Define and add tools](/docs/sdk/tool-assistant/)
- [Build a team of agents](/docs/sdk/agent-team/)
- [Sessions, agents, definitions, and tasks](/docs/sdk/runtime/)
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
- [Structured results](/docs/sdk/results/)
- [Workspaces, identities, and credentials](/docs/sdk/resources/)
- [Messaging interfaces and delivery](/docs/sdk/messaging/)
- [SDK package and API index](/docs/sdk/api/)
- [Native decision models](/docs/decisions/)
- [Image input](/docs/images/)

