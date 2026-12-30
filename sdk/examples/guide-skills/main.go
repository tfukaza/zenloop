// Command guide-skills registers a disk skill by the path of its SKILL.md and asks
// the agent to load it with load_skill. It sends a real OpenAI request.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
	"github.com/tfukaza/zenloop/sdk/skill"
)

// checklistPath returns the SKILL.md stored beside this source file, so that
// `go run` finds it from any working directory.
func checklistPath() (string, error) {
	_, source, _, ok := runtime.Caller(0)
	if !ok {
		return "", errors.New("cannot locate the example's source directory")
	}
	return filepath.Join(filepath.Dir(source), "SKILL.md"), nil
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
	skillPath, err := checklistPath()
	if err != nil {
		return err
	}
	root := &sdk.Agent{
		Name: "reviewer",
		Parameters: agentctx.AgentParameters{
			Model: m,
		},
		Skills: []skill.Definition{
			{
				Name:        "review-checklist",
				Description: "Checklist for reviewing an API change.",
				Path:        skillPath,
			},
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
	err = session.Start("Load review-checklist and use it to review adding a new public method.")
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
