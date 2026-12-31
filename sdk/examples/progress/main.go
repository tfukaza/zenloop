// Command progress prints model, tool, work, turn, and task events from a tracing
// processor while an agent reads a file. The root agent is retained, so the
// session stays idle until Ctrl-C. It sends real OpenAI requests.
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
	"github.com/tfukaza/zenloop/sdk/tool"
	filetools "github.com/tfukaza/zenloop/sdk/tool/files"
	"github.com/tfukaza/zenloop/sdk/tracing"
)

type progressProcessor struct{ tracing.ProcessorBase }

func (progressProcessor) OnEvent(_ context.Context, e tracing.Event) {
	switch e.Kind {
	case tracing.EventModelStart, tracing.EventModelEnd, tracing.EventToolStart, tracing.EventToolEnd, tracing.EventWorkStart, tracing.EventWorkEnd, tracing.EventTurnEnd, tracing.EventTaskEnd:
		fmt.Printf("%s agent=%s execution=%s model_call=%.0f tool=%s outcome=%s\n", e.Kind, e.Attributes["agent_id"], e.Attributes["task_id"], e.Measurements["model_call"], e.Attributes["tool"], e.Attributes["outcome"])
	}
}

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
		Name:  "reviewer",
		Tools: []tool.Tool{filetools.ReadFile{}},

		Parameters: agentctx.AgentParameters{
			Model:        m,
			RunEnd:       agentctx.RunEndIdle,
			SystemPrompt: "Help the user with clear, practical answers.",
		},
	}
	provider, err := tracing.NewProvider(tracing.Config{Processors: []tracing.Processor{progressProcessor{}}})
	if err != nil {
		return err
	}
	defer func() {
		cleanup, done := context.WithTimeout(context.Background(), 10*time.Second)
		defer done()
		_ = provider.Shutdown(cleanup)
	}()
	session, err := sdk.NewSession(ctx, root, sdk.SessionConfig{WorkingDir: ".", Tracing: provider})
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
