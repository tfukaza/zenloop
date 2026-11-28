// Command tracing demonstrates native recording and optional OTLP export without inference.
package main

import (
	"context"
	"fmt"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/telemetry/jsontrace"
	"github.com/tfukaza/zenloop/sdk/telemetry/oteladapter"
	"github.com/tfukaza/zenloop/sdk/tracing"
	"os"
	"time"
)

type scriptedModel struct{}

func (scriptedModel) ModelID() string { return "scripted" }
func (scriptedModel) Generate(context.Context, model.Request) (model.Response, error) {
	return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "Native tracing is connected."}), StopReason: model.Complete, Usage: model.Usage{InputTokens: 8, OutputTokens: 5, TotalTokens: 13}}, nil
}
func run() error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	adapter, err := oteladapter.NewEnvironmentProcessor(ctx, oteladapter.Config{ServiceName: "zenloop-tracing-example"})
	if err != nil {
		return err
	}
	provider, err := tracing.NewProvider(tracing.Config{Processors: []tracing.Processor{jsontrace.NewProcessor(os.Stderr), adapter}})
	if err != nil {
		return err
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if err := provider.Shutdown(cleanup); err != nil {
			fmt.Fprintln(os.Stderr, "tracing shutdown failed")
		}
	}()
	session, err := sdk.NewSession(ctx, &sdk.Agent{Name: "example", Parameters: agentctx.AgentParameters{Model: scriptedModel{}}}, sdk.SessionConfig{Tracing: provider})
	if err != nil {
		return err
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		_ = session.Close(cleanup)
	}()
	if err := session.Start("Demonstrate tracing"); err != nil {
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
