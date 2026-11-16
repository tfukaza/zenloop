---
layout: ../../../layouts/Docs.astro
title: "Messages, history, and transcripts"
---

# Messages, history, and transcripts


## Example

Runs two prompts on the same agent and prints the retained conversation. The function below accepts the caller’s context. Provider effort is configured beside the model ID, and the root definition is passed separately from session-wide configuration. Credentials default to `OPENAI_API_KEY`, read for each request. Set it before running; no keychain fallback is used.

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
	err = session.Start("Suggest a name for a repository review assistant.")
	if err != nil {
		return err
	}
	result, err := session.Wait(ctx)
	if err != nil {
		return err
	}
	fmt.Println(result.Text)
	err = session.Start("Give that assistant a one-sentence description.")
	if err != nil {
		return err
	}
	result, err = session.Wait(ctx)
	if err != nil {
		return err
	}
	fmt.Println(result.Text)
	history := session.History()
	for i := 0; i < history.Len(); i++ {
		message := history.At(i)
		fmt.Println(message.Role(), message.Text())
	}
	return nil
}
```

<details>
<summary>Complete runnable program and setup</summary>

Run from the repository root. These examples use `gpt-6.1-sol` and make real provider requests; model output can vary. The complete program adds imports, Ctrl-C handling, bounded cleanup, and command-line error reporting.

```sh
go run ./examples/docs/history
```

[Example source](https://github.com/tfukaza/zenloop/blob/main/examples/docs/history/main.go)

```go
// Command history demonstrates Zenloop with a real OpenAI model.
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
	err = session.Start("Suggest a name for a repository review assistant.")
	if err != nil {
		return err
	}
	result, err := session.Wait(ctx)
	if err != nil {
		return err
	}
	fmt.Println(result.Text)
	err = session.Start("Give that assistant a one-sentence description.")
	if err != nil {
		return err
	}
	result, err = session.Wait(ctx)
	if err != nil {
		return err
	}
	fmt.Println(result.Text)
	history := session.History()
	for i := 0; i < history.Len(); i++ {
		message := history.At(i)
		fmt.Println(message.Role(), message.Text())
	}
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

Messages, requests, tool calls, and tool results use immutable wrappers constructed from input values. Independent projections prevent application changes from corrupting stored histories. The working conversation and optional transcript are separate: editing context changes future requests, while transcript logs retain original events. Transcript files do not imply supported restart recovery.

## Detailed contract and examples

## Immutable model and history values

Model requests, messages, tool calls/results, definitions, JSON, and provider
replay are immutable values. Public inspection shares these values safely;
construction uses explicit `*Input` types. This is a complete API cutover.

```go
message := model.NewMessage(model.MessageInput{
    Role: model.User,
    Text: "Inspect the repository.",
})
request := model.NewRequest(model.RequestInput{
    SystemPrompt: "Work carefully.",
    Messages: []model.Message{message},
})
prepared, err := sdk.NewPreparedRequest(selectedModel, request)
if err != nil {
    return err
}
for _, entry := range prepared.Request().Messages().All() {
    fmt.Println(entry.Role(), entry.Text())
}
```

`List[T]` exposes `Len`, `At`, `All`, and immutable `Slice` views. Messages expose
`Role()`, `Text()`, `Reasoning()`, `ToolCalls()`, `ToolResults()`, and `Replay()`.
Raw arguments and tool data expose immutable `model.JSON`: `String`, `Len`,
`Present`, `Valid`, `Equal`, `Decode`, and `WriteTo`. Its constructors retain
exact JSON bytes, including numeric lexemes; consumers decide when invalid
syntax should become an error. JSON serialization returns independently owned
bytes. `Present` distinguishes absent data from present empty data.

Construction freezes supplied mutable data once. Replacing caller slice entries,
changing input bytes/schema maps, or modifying an explicit input cannot change
retained requests or histories. `ToolResult.Error()` and `Work()` return scalar
metadata by value; `HasError()` and `HasWork()` distinguish absence from a present
zero value.

```go
input := request.Input()
replacement := input.Messages[0].Input()
replacement.Text = "Inspect the tests first."
input.Messages[0] = model.NewMessage(replacement)
next := model.NewRequest(input)
// request still contains the original text.
_ = next
```

`Input()` is the explicit allocation boundary for editing. Request inputs copy
message/tool order while retaining immutable values. Message inputs copy their
sequence headers; tool-call/result inputs return owned JSON bytes. Tool-definition
inputs decode owned schemas using `json.Number`, preserving large integers and
number lexemes when rebuilt. `NewToolDefinition` returns an error for schemas
that cannot be represented as JSON.

`RequestInput.RequestOnlyMessages` holds a temporary suffix separately from
retained `Messages`. `Request.Messages()` returns both in wire order;
`Request.RequestOnlyMessages()` exposes the suffix. `Input()` preserves that
classification, and request equality includes it. Context editing and compaction
preserve temporary notices without retaining them in history. See
[prompt caching](https://github.com/tfukaza/zenloop/blob/main/docs/prompt-caching.md) for the provider breakpoint behavior.

Views and cursors keep their backing data alive. A sliced list also shares its
original sequence storage; collect selected values into a new construction input
when the goal is to release the rest of a large history.

`PreparedRequest.Request()` returns its immutable view directly and retains the
request-specific token-count cache. Native counting and generation receive the
same frozen request. An older request remains unchanged after later history
append, reorder, removal, replacement, or session shutdown.

`Session.History()` returns `List[model.Message]`. `ContextWindow` exposes `Len`,
`At`, and `All`; each `ContextMessage` contains scalar identity/kind metadata and
an immutable model message. Construct a replacement with
`NewContextWindow(ContextWindowInput{Messages: entries})`, then apply it through
an active editor. Editors continue to validate IDs and complete tool pairs.
Message/unit cursors retain fixed immutable order and return immutable payloads.
History/window capture can allocate message-order headers; it does not copy the
accumulated JSON payload. Callbacks use the same read-only history/request values.

Native continuation data uses `model.Replay`, containing provider/model/endpoint
scope and ordered immutable JSON blocks. Built-in adapters populate it and reject
or translate incompatible scope through the existing provider-switch/reset
rules. Ordinary replay retains signatures, unknown native fields, block order,
and number lexemes. Explicit builders forward the immutable replay token.
Conversation JSON and transcripts continue to omit native replay; they are not
an agent snapshot format.

The compaction policy compares immutable request prefixes and windows directly.
Its local estimate uses raw data sizes and approximate metadata framing rather
than constructing tool envelopes just to measure their lengths. Estimates remain
labeled estimated, opaque replay remains unguessed, and the existing native-count
threshold, usage accounting, cancellation, and context-reset requirements apply.


## API reference

[Exported types, fields, functions, and methods](/docs/reference/sdk/model/).


## Continue reading

- [Your first SDK agent](/docs/sdk/first-agent/)
- [Define and add tools](/docs/sdk/tool-assistant/)
- [Build a team of agents](/docs/sdk/agent-team/)
- [Sessions, agents, definitions, and tasks](/docs/sdk/runtime/)
- [Lifecycle, scheduling, and cancellation](/docs/sdk/lifecycle/)
- [Models and provider adapters](/docs/sdk/models/)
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

