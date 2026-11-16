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
		Name:  "reviewer",
		Tools: []tool.Tool{builtin.ReadFile{}},
		Callbacks: sdk.AgentCallbacks{OnEvent: []sdk.EventCallback{func(c sdk.EventContext) {
			switch c.Event.Kind {
			case sdk.ModelStart, sdk.ModelEnd, sdk.ToolStart, sdk.ToolEnd, sdk.WorkStart, sdk.WorkEnd, sdk.TurnEnd, sdk.TaskEnd:
				fmt.Printf("%s agent=%s task=%s model_call=%d tool=%s error=%v\n", c.Event.Kind, c.Agent.ID, c.TaskID, c.Event.ModelCall, c.Event.ToolName, c.Event.Err)
			}
		}}},
		Parameters: agentctx.AgentParameters{
			Model:           m,
			DeleteOnTaskEnd: false,
			SystemPrompt:    "Help the user with clear, practical answers.",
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
