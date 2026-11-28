// Command openai composes native decisions with text generation on one client.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
	"github.com/tfukaza/zenloop/sdk/tool"
)

// billingTool uses an application-owned decision model without runtime changes.
type billingTool struct{ model *openai.DecisionModel }

func (billingTool) Definition() tool.Definition {
	return tool.Definition{Name: "classify_billing", Description: "Check whether a ticket concerns billing.", Parameters: map[string]any{"type": "object", "properties": map[string]any{"ticket": map[string]any{"type": "string"}}, "required": []string{"ticket"}, "additionalProperties": false}, OutputSchema: tool.TextSchema()}
}

func (t billingTool) Execute(ctx tool.Context, arguments json.RawMessage) (tool.Result, error) {
	var args struct {
		Ticket string `json:"ticket"`
	}
	if err := tool.DecodeArguments(arguments, &args); err != nil {
		return tool.Result{}, err
	}
	response, err := t.model.Decide(ctx, openai.DecisionRequest{
		Input:     openai.DecisionInput{Text: &args.Ticket},
		Questions: []openai.DecisionQuestion{{Type: "predicate", Name: "billing", Instructions: openai.DecisionContent{Text: new("Is this ticket about billing?")}}},
	})
	if err != nil {
		return tool.Result{}, err
	}
	if len(response.Answers) != 1 || response.Answers[0].Probability == nil {
		return tool.Result{}, fmt.Errorf("billing decision unavailable or refused")
	}
	return tool.Result{Data: tool.Text(fmt.Sprintf("Billing probability: %g", *response.Answers[0].Probability))}, nil
}

func run(ctx context.Context) error {
	client, err := openai.NewClient(openai.ClientConfig{Connection: provider.EnvironmentConnection()})
	if err != nil {
		return err
	}
	decider, err := client.SelectDecisionModel(openai.DecisionModelConfig{Model: os.Getenv("DECISION_MODEL")})
	if err != nil {
		return err
	}
	result, err := (billingTool{model: decider}).Execute(tool.Context{Context: ctx}, json.RawMessage(`{"ticket":"I was charged twice."}`))
	if err != nil {
		return err
	}
	generator, err := client.SelectModel(openai.ModelConfig{Model: os.Getenv("GENERATION_MODEL")})
	if err != nil {
		return err
	}
	response, err := generator.Generate(ctx, model.NewRequest(model.RequestInput{
		Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: "Draft a helpful reply to a customer reporting a duplicate charge. Classification: " + string(result.Data)})},
	}))
	if err != nil {
		return err
	}
	fmt.Println(response.Message.Text())
	return nil
}

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	if err := run(ctx); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
