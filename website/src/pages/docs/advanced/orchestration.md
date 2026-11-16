---
layout: ../../../layouts/Docs.astro
title: "Deterministic agent teams"
---

# Deterministic agent teams


## Example

Prepare risk and validation reviewers without inference, start the root recursively, and print its consolidated recommendation. The function below accepts the caller’s context. Provider effort is configured beside the model ID, and the root definition is passed separately from session-wide configuration. Credentials default to `OPENAI_API_KEY`, read for each request. Set it before running; no keychain fallback is used.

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
			// The host prepares both reviews; the lead only summarizes their results.
			SystemPrompt: "You summarize supplied website migration reviews. Read both reviews and consolidate their risks, validation checklist, and publication recommendation in one final answer. Explain missing or failed reviews. Do not launch additional reviewers.",
		},
		// Declare the child recipes that the host can prepare.
		Subagents: []*sdk.Agent{riskReviewer, validationReviewer},
	}

	session, err := sdk.NewSession(ctx, root, sdk.SessionConfig{})
	if err != nil {
		return err
	}
	defer session.Close(context.Background())
	// Prepare two child conversations without making model calls.
	children, err := session.Spawn(
		sdk.SpawnRequest{Name: "risk_reviewer", Instruction: "Identify operational risks in this plan: migrate a static website to Astro and publish it immediately."},
		sdk.SpawnRequest{Name: "validation_reviewer", Instruction: "Recommend validation checks for this plan: migrate a static website to Astro and publish it immediately."},
	)
	if err != nil {
		return err
	}
	// Start both reviews concurrently. The lead runs after both tasks finish.
	if err := session.Start("Summarize both reviews and recommend next steps."); err != nil {
		return err
	}
	// Wait for the lead's consolidated answer, then print it.
	result, err := session.Wait(ctx)
	if err != nil {
		return err
	}
	fmt.Println(result.Text)
	// The same Wait API also retrieves a child's retained review.
	riskReview, err := children[0].Wait(ctx)
	if err != nil {
		return err
	}
	fmt.Println(riskReview.Text)
	return nil
}
```

<details>
<summary>Complete runnable program and setup</summary>

Run from the repository root. These examples use `gpt-6.1-sol` and make real provider requests; model output can vary. The complete program adds imports, Ctrl-C handling, bounded cleanup, and command-line error reporting.

```sh
go run ./examples/docs/retained-team
```

[Example source](https://github.com/tfukaza/zenloop/blob/main/examples/docs/retained-team/main.go)

```go
// Command retained-team demonstrates Zenloop with a real OpenAI model.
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
			// The host prepares both reviews; the lead only summarizes their results.
			SystemPrompt: "You summarize supplied website migration reviews. Read both reviews and consolidate their risks, validation checklist, and publication recommendation in one final answer. Explain missing or failed reviews. Do not launch additional reviewers.",
		},
		// Declare the child recipes that the host can prepare.
		Subagents: []*sdk.Agent{riskReviewer, validationReviewer},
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
	// Prepare two child conversations without making model calls.
	children, err := session.Spawn(
		sdk.SpawnRequest{Name: "risk_reviewer", Instruction: "Identify operational risks in this plan: migrate a static website to Astro and publish it immediately."},
		sdk.SpawnRequest{Name: "validation_reviewer", Instruction: "Recommend validation checks for this plan: migrate a static website to Astro and publish it immediately."},
	)
	if err != nil {
		return err
	}
	// Start both reviews concurrently. The lead runs after both tasks finish.
	if err := session.Start("Summarize both reviews and recommend next steps."); err != nil {
		return err
	}
	// Wait for the lead's consolidated answer, then print it.
	result, err := session.Wait(ctx)
	if err != nil {
		return err
	}
	fmt.Println(result.Text)
	// The same Wait API also retrieves a child's retained review.
	riskReview, err := children[0].Wait(ctx)
	if err != nil {
		return err
	}
	fmt.Println(riskReview.Text)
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

Prepare a fixed team in Go when delegation is known ahead of time. Spawn stores each assignment without making model calls. Starting the root recursively starts its prepared descendants, runs sibling reviews concurrently, and waits for all reviews before asking the lead to summarize.

## Why prepare the team in Go?

When every request needs exactly one risk review and one validation review, asking
the lead to choose those same delegates spends a model call on a fixed decision.
Prepare both child sessions with `Spawn`, then call `Start` on the root. The SDK
runs the sibling reviews concurrently and gives the lead both terminal results
before its first model call.

`SpawnRequest.Name` selects a declared `Agent.Subagents` recipe; `Instruction`
is the child's stored initial assignment. `Spawn` returns one `*sdk.Session` per
request, in request order. It does not call a model. Repeated recipe names create
distinct child conversations. Empty batches are rejected.

The handles expose the same API, but ownership follows the tree: `Wait`, work
inspection, and state snapshots are scoped to the target subtree. `Observe`
subscriptions close with their target session; shared-runtime activity can cause
extra coalesced invalidations, so reread the scoped snapshots. `Files` and
`WorkingDir` expose shared runtime resources, and `SetWorkLimits` changes the
shared runtime budget. A child must not close the borrowed filesystem.

## One API for roots and children

```go
func (s *Session) Spawn(requests ...SpawnRequest) ([]*Session, error)
func (s *Session) Start(instruction string) error
func (s *Session) Wait(ctx context.Context) (TaskResult, error)
func (s *Session) Close(ctx context.Context) error
```

Starting a conversation recursively starts its already prepared, never-started
descendants. It does not create every registered recipe. Completed children are
not restarted; already running children are joined. Each parent waits for its
participating children before its own model call. New input stays queued while
that barrier is active.

Starting a child directly before its parent has successfully started returns
`ErrParentNotStarted`. A recursive start admits the parent first, so it can start
its children without violating that rule. Unknown recipes, invalid batches,
insufficient capacity, and initialization failures reject admission without
launching a partial batch.

A failed or canceled child counts as terminal. Its siblings continue, and the
parent receives the child's status and error so it can explain an incomplete
review instead of inventing findings. Results are delivered once in request order.

## Waiting and follow-ups

`root.Wait(ctx)` waits for its subtree to settle, including automatic summaries,
and returns the root's latest result. `child.Wait(ctx)` applies the same rule to
that child's subtree. It does not wait for the parent or unrelated siblings.
The wait context controls only waiting; canceling it does not cancel execution.
Waiting on an unstarted session returns `ErrNotStarted`.

After the parent has started once, an open, healthy child can accept follow-ups:

```go
if err := children[0].Start("Expand on the rollback risks."); err != nil {
    return err
}
review, err := children[0].Wait(ctx)
if err != nil {
    return err
}
fmt.Println(review.Text)
```

The existing conversation is retained. Later child results notify the parent
automatically; the initial group does not permanently bind the children together.
Repeated waits return retained results until further work completes. Quiescence
is a barrier for current work, not a guarantee against future submissions.

## Shutdown is separate from waiting for an answer

`Close` cancels and joins the target subtree while retaining inspection history.
Closing a child leaves its parent, siblings, and shared resources alive. Root
shutdown releases the shared runtime resources after owned work joins.
`Cancel` requests shutdown without waiting; `WaitClosed` and `Done` observe its
completion. Never synchronously join shutdown from an owned tool or callback.

The introductory [agent team example](/docs/sdk/agent-team/) instead lets the model
choose when to delegate using `spawn_agent`. That tool creates and starts children
immediately during a running parent task. See [lifecycle and cancellation](/docs/sdk/lifecycle/)
for complete shutdown and deletion contracts.


## API reference

[Exported types, fields, functions, and methods](/docs/reference/sdk/).


## Continue reading

- [Provider clients and authentication](/docs/advanced/authentication/)

