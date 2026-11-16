// Command tools demonstrates Zenloop with a real OpenAI model.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
	"github.com/tfukaza/zenloop/sdk/tool"
)

func run() error {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	client, err := openai.NewClient(openai.ClientConfig{})
	if err != nil {
		return err
	}
	clients, err := model.NewClientSet(map[string]model.Client{"openai": client})
	if err != nil {
		return err
	}
	m, err := clients.Select("openai", openai.ModelConfig{Model: "gpt-6.1-sol", ReasoningEffort: "high"})
	if err != nil {
		return err
	}

	root := &sdk.Agent{Clients: clients,
		Name: "assistant",
		Parameters: agentctx.AgentParameters{
			Model:        m,
			SystemPrompt: "Use the conversion tool for temperature calculations.",
		},
		Tools: []tool.Tool{
			ToFahrenheit{DecimalPlaces: 1},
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
	err = session.Start("Use to_fahrenheit to convert 22 Celsius to Fahrenheit.")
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

const (
	ToFahrenheitName        = "to_fahrenheit"
	ToFahrenheitDescription = `Convert a temperature from Celsius to Fahrenheit.
Use this when reporting a temperature in Fahrenheit.`
)

type ToFahrenheit struct {
	DecimalPlaces int
}

// TemperatureInput contains the temperature to convert.
type TemperatureInput struct {
	Celsius float64 `json:"celsius" description:"Temperature in Celsius."`
}

type TemperatureOutput struct {
	Text string `json:"text"`
}

func (t ToFahrenheit) Run(ctx tool.Context, input TemperatureInput) (TemperatureOutput, error) {
	if err := ctx.Err(); err != nil {
		return TemperatureOutput{}, err
	}
	return TemperatureOutput{Text: fmt.Sprintf("%.*f F", t.DecimalPlaces, input.Celsius*9/5+32)}, nil
}

func (t ToFahrenheit) Describe(ctx tool.DescriptionContext) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return fmt.Sprintf("Convert a temperature from Celsius to Fahrenheit.\nDecimal places: %d. Include the unit.", t.DecimalPlaces), nil
}
