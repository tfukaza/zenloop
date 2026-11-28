// Command identities demonstrates readable identity with a deterministic model.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
)

type demoModel struct{}

func (demoModel) ModelID() string { return "identity-demo" }
func (demoModel) Generate(ctx context.Context, request model.Request) (model.Response, error) {
	if err := ctx.Err(); err != nil {
		return model.Response{}, err
	}
	last := request.Messages().At(request.Messages().Len() - 1)
	if last.Role() == model.User {
		start := strings.LastIndex(request.SystemPrompt(), "<agent-identity>")
		if start < 0 {
			return model.Response{}, fmt.Errorf("missing identity")
		}
		fmt.Println(request.SystemPrompt()[start:])
		return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "native-call-1", Name: "inspect", Arguments: json.RawMessage(`{}`)})}}), StopReason: model.ToolCalls}, nil
	}
	if last.Role() != model.Tool || last.ToolResults().Len() != 1 {
		return model.Response{}, fmt.Errorf("unexpected conversation")
	}
	fmt.Println("Tool result:", last.ToolResults().At(0).Envelope())
	return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "Done."}), StopReason: model.Complete}, nil
}

func run() error {
	ctx := context.Background()
	inspect := exampleTool1{Fn: func(c tool.Context, _ struct{}) (tool.TextResult, error) {
		return tool.TextResult{Text: c.Agent.ID + " invoked " + c.CallID}, nil
	}}

	s, err := sdk.NewSession(ctx, &sdk.Agent{Name: "reviewer", Parameters: agentctx.AgentParameters{Model: demoModel{}}, Tools: []tool.Tool{inspect}}, sdk.SessionConfig{})
	if err != nil {
		return err
	}
	defer s.Close(ctx)
	err = s.Start("Identify yourself and invoke inspect.")
	if err != nil {
		return err
	}
	_, err = s.Wait(ctx)
	return err
}
func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

const (
	exampleTool1Name        = "inspect"
	exampleTool1Description = "Report this invocation's identity."
)

type exampleTool1 struct {
	Fn func(c tool.Context, _ struct{}) (tool.TextResult, error)
}

func (t exampleTool1) Run(ctx tool.Context, input struct{}) (tool.TextResult, error) {
	return t.Fn(ctx, input)
}
