// Command models demonstrates explicit model selection between independent tasks.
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
	m, err := client.SelectModel(openai.ModelConfig{Model: os.Getenv("ZENLOOP_MODEL")})
	if err != nil {
		return err
	}

	root := &sdk.Agent{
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
	if err := session.Start("Suggest one step for reviewing a small Go project."); err != nil {
		return err
	}
	first, err := session.Wait(ctx)
	if err != nil {
		return err
	}
	fmt.Println(first.Text)
	// These are independent tasks: explicitly discard the old working context.
	if err := session.EditContext(ctx, func(c sdk.ContextEditContext) error { return c.Editor.Select() }); err != nil {
		return err
	}

	next, err := client.SelectModel(openai.ModelConfig{Model: os.Getenv("ZENLOOP_NEXT_MODEL")})
	if err != nil {
		return err
	}

	operation, err := session.Update(ctx, sdk.AgentUpdate{Parameters: sdk.AgentParametersUpdate{Model: &next}})
	if err != nil {
		return err
	}
	if _, err := operation.Wait(ctx); err != nil {
		return err
	}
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
