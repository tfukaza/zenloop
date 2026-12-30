// Command background runs the same file tool two ways. The host starts ReadFile
// as background work with Session.StartTool and waits on its work handle; the
// agent then calls it during a task. Paths resolve against the session's
// WorkingDir. It sends a real OpenAI request.
package main

import (
	"context"
	"encoding/json"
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
		Name: "assistant",
		Parameters: agentctx.AgentParameters{
			Model: m,
		},
		Tools: []tool.Tool{
			filetools.ReadFile{},
		},
	}
	session, err := sdk.NewSession(ctx, root, sdk.SessionConfig{WorkingDir: "."})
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
	work, err := session.StartTool("read", json.RawMessage(`{"path":"README.md"}`))
	if err != nil {
		return err
	}
	output, err := work.Wait(ctx)
	if err != nil {
		return err
	}
	fmt.Println(string(output.Data))
	err = session.Start("Read README.md and summarize its purpose.")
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
