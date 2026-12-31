// Command retained-team has the host orchestrate a team: Session.PrepareChildren prepares two
// specialist subagents, the root task runs after both finish, and the host reads a
// child's retained result. It sends real OpenAI requests.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
	"github.com/tfukaza/zenloop/sdk/workflow"
)

func run() error {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	client, err := openai.NewClient(openai.ClientConfig{Connection: provider.EnvironmentConnection()})
	if err != nil {
		return err
	}
	m, err := client.SelectModel(openai.ModelConfig{Model: "gpt-6.1-sol", ReasoningEffort: "high"})
	if err != nil {
		return err
	}
	// These recipes describe specialists; registering them does not start work.
	riskReviewer := &sdk.Agent{
		Name:        "risk_reviewer",
		Description: "Identify operational risks in a website migration plan.",
		Parameters: agentctx.AgentParameters{
			Model:        m,
			SystemPrompt: "Review the supplied plan for operational risks. Return a short list of risks and mitigations.",
		},
	}
	validationReviewer := &sdk.Agent{
		Name:        "validation_reviewer",
		Description: "Recommend validation checks for a website migration plan.",
		Parameters: agentctx.AgentParameters{
			Model:        m,
			SystemPrompt: "Review the supplied plan and propose a short validation checklist before publication.",
		},
	}
	root := &sdk.Agent{
		Name: "lead",
		Parameters: agentctx.AgentParameters{
			Model:              m,
			ResumeOnChildReply: new(false),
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
	children, err := session.PrepareChildren(
		sdk.SpawnRequest{Name: "risk_reviewer", Instruction: "Identify operational risks in this plan: migrate a static website to Astro and publish it immediately."},
		sdk.SpawnRequest{Name: "validation_reviewer", Instruction: "Recommend validation checks for this plan: migrate a static website to Astro and publish it immediately."},
	)
	if err != nil {
		return err
	}
	// Start both reviews concurrently. The lead runs after both tasks finish.
	if err := workflow.StartTeam(ctx, session, children, "Summarize both reviews and recommend next steps."); err != nil {
		return err
	}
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
