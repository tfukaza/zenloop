// Command identities prints the identity section an agent sees and the agent and
// call IDs a tool receives. It uses a deterministic model and needs no credentials.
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
	var last model.Message
	identity := ""
	for _, message := range request.Messages().All() {
		if message.Role() == model.Developer {
			if strings.Contains(message.Text(), "identity/self") {
				identity = message.Text()
			}
		} else {
			last = message
		}
	}
	if last.Role() == model.User {
		if identity == "" {
			return model.Response{}, fmt.Errorf("missing identity")
		}
		fmt.Println(identity)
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
	s, err := sdk.NewSession(ctx, &sdk.Agent{Name: "reviewer", Parameters: agentctx.AgentParameters{Model: demoModel{}, SystemPromptSections: []string{"identity"}}, Tools: []tool.Tool{inspectIdentity{}}}, sdk.SessionConfig{})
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
	inspectIdentityName        = "inspect"
	inspectIdentityDescription = "Report this invocation's identity."
)

// inspectIdentity reports which agent invoked it and under which call ID.
type inspectIdentity struct{}

func (inspectIdentity) Run(ctx tool.Context, _ struct{}) (tool.TextResult, error) {
	return tool.TextResult{Text: ctx.Agent.ID + " invoked " + ctx.CallID}, nil
}
