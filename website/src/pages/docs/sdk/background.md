---
layout: ../../../layouts/Docs.astro
title: "Background work"
---

# Background work


## Example

Starts a host-requested read operation, joins its result, then runs a model task. The function below accepts the caller’s context. Provider effort is configured beside the model ID, and the root definition is passed separately from session-wide configuration. Credentials default to `OPENAI_API_KEY`, read for each request. Set it before running; no keychain fallback is used.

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
			Model: m,
		},
		Tools: []tool.Tool{
			builtin.ReadFile{},
		},
	}
	session, err := sdk.NewSession(ctx, root, sdk.SessionConfig{})
	if err != nil {
		return err
	}
	defer session.Close(context.Background())
	work, err := session.StartTool("read", json.RawMessage(`{"path":"README.md"}`))
	if err != nil {
		return err
	}
	output, err := work.Wait(ctx)
	if err != nil {
		return err
	}
	fmt.Println(string(output))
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
go run ./examples/docs/background
```

[Example source](https://github.com/tfukaza/zenloop/blob/main/examples/docs/background/main.go)

```go
// Command background demonstrates Zenloop with a real OpenAI model.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/builtin"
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
			Model: m,
		},
		Tools: []tool.Tool{
			builtin.ReadFile{},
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
	work, err := session.StartTool("read", json.RawMessage(`{"path":"README.md"}`))
	if err != nil {
		return err
	}
	output, err := work.Wait(ctx)
	if err != nil {
		return err
	}
	fmt.Println(string(output))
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

Background execution separates invocation from completion. A work handle exposes identity and status; controllers provide lifecycle control. Completion is delivered according to SDK scheduling and delivery policy. Choose task or session lifetime consciously and bound concurrency. A caller timing out while waiting does not necessarily stop the underlying session-owned operation.

## Detailed contract and examples

## Background tools and subagents

Root-file examples containing agent settings belong under `root:` (or `defaults:`
when inherited by children). Subagent Markdown frontmatter remains unwrapped.
See [configuration APIs](/docs/harness/embedding/) for the complete document format.

Zenloop's SDK owns background tool executions and child-agent tasks. The same
session owns their filesystem access, cancellation, retained handles, and cleanup.
Agents retain independent conversations. Model/tool implementations and callback
captures still follow their shared concurrent-use contracts.

## Tool execution policies

Go callers can configure any supported tool using a wrapper:

```go
tests, err := tool.WithExecution(builtin.Shell{}, tool.ExecutionOptions{
    Mode: tool.ModelChoice,
    Lifetime: work.SessionLifetime,
    Timeout: 15 * time.Minute,
})
if err != nil { return err }
root := &sdk.Agent{
    Name: "coder",
    Parameters: agentctx.AgentParameters{Model: codingModel},
    Tools: append([]tool.Tool{builtin.ReadFile{}, tests}, builtin.BackgroundTools()...),
    Subagents: []*sdk.Agent{reviewer},
}
```

Unwrapped tools use `ForegroundOnly`. `BackgroundOnly` always returns a retained
handle immediately. `ModelChoice` adds a Boolean `background` argument to the
advertised schema; omission means foreground execution. The SDK validates and
removes that scheduling argument before passing business arguments to the tool.
A conflicting `background` property or unsupported root schema composition is an
error. Original model arguments and native provider replay remain unchanged.

`Timeout: 0` inherits the invoking agent's `ToolTimeout`. Explicit positive
values override it. Session-lifetime work survives a completed or canceled parent
task; task-lifetime work stops when its launching task ends. Neither lifetime
survives session shutdown. Deleting the root ends the session and joins its
subtree; deleting only a child does not end the session. A wait deadline limits waiting without canceling work.

## Subagents and controls

Declaring `Subagents` advertises the asynchronous `spawn_agent` tool. It resolves
only an available definition from the invoking turn's captured configuration and
returns child-agent and task IDs. Each child has a new conversation and retained
tasks. Host code can inspect the retained roster and look up a child session by ID.
Host-facing `Session.Spawn` instead prepares idle child sessions for a later
recursive `Start`; see [deterministic orchestration](/docs/advanced/orchestration/).

`builtin.BackgroundTools()` returns a fresh slice containing `WaitTool`,
`WaitAgent`, `ListBackground`, and `CancelBackground`. Each tool remains available
individually. These controls access only work directly invoked by their calling
agent; the host SDK can inspect the session. Wait tools return status, while
completion messages deliver output once. Waiting for an agent targets a specific
task, not that agent's future tasks or its descendants.

Session-wide limits default to four active background tools and sixteen active
subagent tasks. Excess work is rejected before execution rather than queued.
Changing work limits applies to later admission without preempting existing work.

## Results and continuation

A request-only `<background-work>` notice lists the current agent's directly
invoked active work. It is rebuilt before requests, contains no completed work,
and does not enter conversation history.

Each completion is retained and delivered once as an escaped
`<background-result>` message. Delivery respects complete tool-call/result units
and context-editing scopes. An active agent sees the completion at a safe boundary;
an idle agent automatically starts a continuation. Several available results can
be delivered together. Continuing never inserts a synthetic user instruction.

Explicit cancellation suppresses automatic continuation until a new explicit
start. Work follows its configured lifetime independently. Failed histories are
not silently repaired or retried; pending results remain retained for inspection.

## Coding harness

Agent YAML and Markdown frontmatter can select built-in management tools and
configure execution policies:

```yaml
tools: [read, bash, wait_tool, wait_agent, list_background, cancel_background]
execution:
  bash:
    mode: model-choice
    lifetime: session
    timeout: 15m
subagent_lifetime: session
subagents: [reviewer]
```

Modes are `foreground-only`, `background-only`, and `model-choice`. Lifetimes are
`session` and `task`. Policies inherit from `.agent/config.yaml`, with child
entries overriding individual fields. Inherited policies for unselected tools are
ignored. Root-only Go and CLI overrides retain their existing precedence. The
harness's default shell permits model choice; file operations and management
controls run in the foreground. Policies and definitions captured by active work
are unaffected by reload.

The CLI waits for background work and automatic continuations before reporting
its final result. It prints the latest root task's text and aggregates statistics
from all agent tasks. Use `--max-background-tools` and `--max-subagent-tasks` to
configure admission limits. An interrupt shuts down the owning session.

`Session.WaitIdle(ctx)` waits for current session work without canceling it.
`Session.Close(ctx)` closes admission, cancels all owned work, joins cleanup, and
then closes resources. The SDK application chooses when to close; closing directly
after the initial task ends intentionally cancels remaining background work.

State retention is in RAM. Inter-agent steering, durable restoration, automatic
retention policies, and OS isolation are separate features.

## Progress and waiting

A turn ends after foreground tool results or background-launch receipts are
committed. Observe it with `OnEvent` and `TurnEnd`. Background `WorkStart` and
`WorkEnd` track the actual execution lifetime, which can extend beyond that turn.
All progress hooks are opt-in. Use `Task.Wait` for one answer, `Session.WaitIdle`
for current work settling, and `Session.WaitClosed` for full session shutdown. A retained
idle root keeps the last wait pending until shutdown is requested.


## API reference

[Exported types, fields, functions, and methods](/docs/reference/sdk/work/).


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
- [Callbacks and events](/docs/sdk/callbacks/)
- [Runtime configuration and capability policy](/docs/sdk/configuration/)
- [Context management and compaction](/docs/sdk/context/)
- [Structured results](/docs/sdk/results/)
- [Workspaces, identities, and credentials](/docs/sdk/resources/)
- [Messaging interfaces and delivery](/docs/sdk/messaging/)
- [SDK package and API index](/docs/sdk/api/)

