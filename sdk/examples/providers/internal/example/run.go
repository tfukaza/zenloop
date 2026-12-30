// Package example contains the common runner for the single-provider examples.
package example

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	filetools "github.com/tfukaza/zenloop/sdk/tool/files"
	"github.com/tfukaza/zenloop/sdk/tool/shell"
)

func Run(m model.Model, setupErr error) {
	if err := run(m, setupErr); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(m model.Model, err error) error {
	if err != nil {
		return err
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	input, err := io.ReadAll(os.Stdin)
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(input)) == "" {
		return fmt.Errorf("pipe a prompt to stdin; set ZENLOOP_MODEL and save your provider key with zlc auth login")
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	session, err := sdk.NewSession(ctx,
		&sdk.Agent{
			Name: "assistant",

			Tools: []tool.Tool{
				filetools.ReadFile{},
				filetools.WriteFile{},
				shell.Shell{},
			},
			Parameters: agentctx.AgentParameters{
				Model:        m,
				SystemPrompt: "Complete the task using the available host tools.",
			},
		}, sdk.SessionConfig{WorkingDir: cwd})
	if err != nil {
		return err
	}
	defer session.Close(context.Background())
	err = session.Start(string(input))
	if err != nil {
		return err
	}
	result, err := session.Wait(ctx)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(os.Stdout, result.Text)
	return err
}
