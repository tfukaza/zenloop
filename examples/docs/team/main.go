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
