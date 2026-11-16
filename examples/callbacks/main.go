// Command callbacks demonstrates gates, observations, and explicit continuation.
// It uses a deterministic model and needs no provider credentials.
package main

import (
	"context"
	"fmt"
	"os"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
)

type demoModel struct{}

func (demoModel) ModelID() string { return "callback-demo" }
func (demoModel) Generate(ctx context.Context, _ model.Request) (model.Response, error) {
	return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "Reviewed."}), StopReason: model.Complete}, ctx.Err()
}

func run() error {
	ctx := context.Background()
	reviews := 0
	session, err := sdk.NewSession(ctx, &sdk.Agent{
		Name: "reviewer", Parameters: agentctx.AgentParameters{Model: demoModel{}, SystemPrompt: "Review the task."},
		Callbacks: sdk.AgentCallbacks{
			BeforeModel: []sdk.BeforeModelCallback{func(c sdk.ModelRequestContext) error { return c.Err() }},
			AfterModel: []sdk.AfterModelCallback{func(c sdk.ModelResultContext) {
				fmt.Printf("model call %d: invoked=%t error=%v\n", c.ModelCall, c.Invoked, c.Err)
			}},
			ReviewTaskResult: func(sdk.TaskEndContext) (sdk.TaskEndDecision, error) {
				reviews++
				return sdk.TaskEndDecision{Continue: reviews == 1, Feedback: "Double-check the result."}, nil
			},
			AfterTask: []sdk.AfterTaskCallback{func(c sdk.TaskResultContext) { fmt.Printf("task: %s, %d model calls\n", c.Status, c.Result.ModelCalls) }},
		},
	}, sdk.SessionConfig{})
	if err != nil {
		return err
	}
	defer session.Close(ctx)
	err = session.Start("Review this task.")
	if err != nil {
		return err
	}
	_, err = session.Wait(ctx)
	return err
}
func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
