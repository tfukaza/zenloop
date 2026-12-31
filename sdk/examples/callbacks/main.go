// Command callbacks demonstrates agent, tool, and session hooks.
// It uses a deterministic model and needs no provider credentials.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
)

type demoModel struct{ calls int }

func (*demoModel) ModelID() string { return "callback-demo" }
func (m *demoModel) Generate(ctx context.Context, request model.Request) (model.Response, error) {
	m.calls++
	if m.calls == 1 {
		call := model.NewToolCall(model.ToolCallInput{ID: "publish-demo", Name: "publish", Arguments: json.RawMessage(`{}`)})
		return model.Response{
			Message:    model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{call}}),
			StopReason: model.ToolCalls,
		}, ctx.Err()
	}
	last := request.Messages().At(request.Messages().Len() - 1)
	if results := last.ToolResults(); results.Len() != 0 && results.At(0).HasError() {
		fmt.Printf("The model received %q\n", results.At(0).Error().Message)
	}
	return model.Response{
		Message:    model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "The draft is ready for approval."}),
		StopReason: model.Complete,
	}, ctx.Err()
}

type publishTool struct{}

func (publishTool) Definition() tool.Definition {
	return tool.Definition{
		Name: "publish", Description: "Publish the current draft.",
		Parameters: map[string]any{"type": "object"}, OutputSchema: tool.TextSchema(),
		Callbacks: tool.Callbacks{
			BeforeCall: []tool.BeforeCallCallback{func(tool.CallContext) error {
				return errors.New("Approval is required before publishing this draft.")
			}},
			AfterCall: []tool.AfterCallCallback{func(c tool.CallResultContext) {
				fmt.Printf("Publish implementation called: %t\n", c.Invoked)
			}},
		},
	}
}

func (publishTool) Execute(tool.Context, json.RawMessage) (tool.Result, error) {
	return tool.Result{Data: tool.Text("Published.")}, nil
}

func run() error {
	ctx := context.Background()
	session, err := sdk.NewSession(ctx, &sdk.Agent{
		Name: "reviewer", Parameters: agentctx.AgentParameters{Model: &demoModel{}, SystemPrompt: "Review the draft."},
		Tools: []tool.Tool{publishTool{}},
		Callbacks: sdk.AgentCallbacks{
			BeforeModel: []sdk.BeforeModelCallback{func(c sdk.ModelRequestContext) error { return c.Err() }},
		},
	}, sdk.SessionConfig{Callbacks: sdk.SessionCallbacks{
		AfterTask: []sdk.AfterTaskCallback{func(c sdk.TaskResultContext) {
			fmt.Printf("Task %s ended after %d model calls (error %v)\n", c.TaskID, c.Result.ModelCalls, c.Err)
		}},
		AfterClose: []sdk.AfterCloseCallback{func(c sdk.SessionCloseContext) {
			fmt.Printf("Session %s closed\n", c.AgentID)
		}},
	}})
	if err != nil {
		return err
	}
	defer session.Close(ctx)
	err = session.Start("Review this draft and try to publish it.")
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
