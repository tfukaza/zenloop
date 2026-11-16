---
layout: ../../../layouts/Docs.astro
title: "Build a team of agents"
---

# Build a team of agents


## Example

Starts one lead task. The lead launches two specialist reviews asynchronously, waits for their results, and returns a consolidated recommendation. The function below accepts the caller’s context. Provider effort is configured beside the model ID, and the root definition is passed separately from session-wide configuration. Credentials default to `OPENAI_API_KEY`, read for each request. Set it before running; no keychain fallback is used.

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
	// These recipes describe specialists; registering them does not start work.
	riskReviewer := &sdk.Agent{Clients: clients,
		Name:        "risk_reviewer",
		Description: "Identify operational risks in a website migration plan.",
		Parameters: agentctx.AgentParameters{
			Model:        m,
			SystemPrompt: "Review the supplied plan for operational risks. Return a short list of risks and mitigations.",
		},
	}
	validationReviewer := &sdk.Agent{Clients: clients,
		Name:        "validation_reviewer",
		Description: "Recommend validation checks for a website migration plan.",
		Parameters: agentctx.AgentParameters{
			Model:        m,
			SystemPrompt: "Review the supplied plan and propose a short validation checklist before publication.",
		},
	}
	root := &sdk.Agent{Clients: clients,
		Name: "lead",
		Parameters: agentctx.AgentParameters{
			Model: m,
			// Ask the model to delegate both reviews before waiting for either result.
			SystemPrompt: "You coordinate website migration reviews. Use spawn_agent to launch risk_reviewer and validation_reviewer with the supplied plan before waiting for either. Use wait_agent with each returned task_id to wait for both reviews. Read their delivered results and summarize the risks, validation checklist, and publication recommendation in one final answer. If delegation fails, explain the limitation; do not invent a review.",
		},
		// Subagents makes spawn_agent available; WaitAgent lets the lead await reviews.
		Subagents: []*sdk.Agent{riskReviewer, validationReviewer},
		Tools:     []tool.Tool{builtin.WaitAgent{}},
	}

	session, err := sdk.NewSession(ctx, root, sdk.SessionConfig{})
	if err != nil {
		return err
	}
	defer session.Close(context.Background())
	// The host submits only the root task. The lead coordinates its specialists.
	err = session.Start("Review this plan: migrate a static website to Astro and publish it immediately.")
	if err != nil {
		return err
	}
	// Wait for the lead's consolidated answer, then print it.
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
go run ./examples/docs/team
```

[Example source](https://github.com/tfukaza/zenloop/blob/main/examples/docs/team/main.go)

```go
// Command team demonstrates Zenloop with a real OpenAI model.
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
	// These recipes describe specialists; registering them does not start work.
	riskReviewer := &sdk.Agent{Clients: clients,
		Name:        "risk_reviewer",
		Description: "Identify operational risks in a website migration plan.",
		Parameters: agentctx.AgentParameters{
			Model:        m,
			SystemPrompt: "Review the supplied plan for operational risks. Return a short list of risks and mitigations.",
		},
	}
	validationReviewer := &sdk.Agent{Clients: clients,
		Name:        "validation_reviewer",
		Description: "Recommend validation checks for a website migration plan.",
		Parameters: agentctx.AgentParameters{
			Model:        m,
			SystemPrompt: "Review the supplied plan and propose a short validation checklist before publication.",
		},
	}
	root := &sdk.Agent{Clients: clients,
		Name: "lead",
		Parameters: agentctx.AgentParameters{
			Model: m,
			// Ask the model to delegate both reviews before waiting for either result.
			SystemPrompt: "You coordinate website migration reviews. Use spawn_agent to launch risk_reviewer and validation_reviewer with the supplied plan before waiting for either. Use wait_agent with each returned task_id to wait for both reviews. Read their delivered results and summarize the risks, validation checklist, and publication recommendation in one final answer. If delegation fails, explain the limitation; do not invent a review.",
		},
		// Subagents makes spawn_agent available; WaitAgent lets the lead await reviews.
		Subagents: []*sdk.Agent{riskReviewer, validationReviewer},
		Tools:     []tool.Tool{builtin.WaitAgent{}},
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
	// The host submits only the root task. The lead coordinates its specialists.
	err = session.Start("Review this plan: migrate a static website to Astro and publish it immediately.")
	if err != nil {
		return err
	}
	// Wait for the lead's consolidated answer, then print it.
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

The host starts one root task and prints its final answer. The lead is instructed to spawn both specialists before waiting, allowing their reviews to overlap. Delegation is model-driven. The child sessions share the root’s runtime resources and keep independent conversations. See [Deterministic agent teams](/docs/advanced/orchestration/) for advanced host-controlled orchestration.

## API reference

[Exported types, fields, functions, and methods](/docs/reference/sdk/).


## Continue reading

- [Your first SDK agent](/docs/sdk/first-agent/)
- [Define and add tools](/docs/sdk/tool-assistant/)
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
- [Structured results](/docs/sdk/results/)
- [Workspaces, identities, and credentials](/docs/sdk/resources/)
- [Messaging interfaces and delivery](/docs/sdk/messaging/)
- [SDK package and API index](/docs/sdk/api/)

