// Command first-agent is the smallest complete agent: it selects an OpenAI model,
// opens a session, starts one task, and prints the reply.
package main

import (
	"context"
	"fmt"
	"log"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
)

func main() {
	// Report errors after run has finished its cleanup.
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	ctx := context.Background() // Use one context for the session and its wait.
	// Read the API key from OPENAI_API_KEY when sending a request.
	client, err := openai.NewClient(openai.ClientConfig{Connection: provider.EnvironmentConnection()})
	if err != nil {
		return err
	}
	model, err := client.SelectModel(openai.ModelConfig{Model: "gpt-5-mini"})
	if err != nil {
		return err
	}

	agent := &sdk.Agent{
		Parameters: agentctx.AgentParameters{Model: model},
	}
	// Open a session to run the agent and hold its conversation.
	session, err := sdk.NewSession(ctx, agent, sdk.SessionConfig{})
	if err != nil {
		return err
	}
	defer session.Close(ctx)

	if err := session.Start("Why did the chicken cross the Zen garden?"); err != nil {
		return err
	}
	result, err := session.Wait(ctx)
	if err != nil {
		return err
	}
	fmt.Println(result.Text)
	return nil
}
