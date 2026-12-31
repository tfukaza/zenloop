// Command structured sets Agent.OutputSchema and prints the validated JSON result
// from SessionResult.Output. It sends a real OpenAI request.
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

	root := &sdk.Agent{
		Name: "planner",
		Parameters: agentctx.AgentParameters{
			Model: m,
		},
		OutputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"summary": map[string]any{
					"type": "string",
				},
			},
			"required": []string{
				"summary",
			},
			"additionalProperties": false,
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
	err = session.Start("Summarize the benefit of compiling documentation examples.")
	if err != nil {
		return err
	}
	result, err := session.Wait(ctx)
	if err != nil {
		return err
	}
	fmt.Println(string(result.Output))

	return nil
}
func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
