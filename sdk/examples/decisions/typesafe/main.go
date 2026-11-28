// Command typesafe evaluates a ticket without starting an agent session.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"

	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/typesafe"
)

func run(ctx context.Context) error {
	client, err := typesafe.NewClient(typesafe.ClientConfig{Connection: provider.EnvironmentConnection()})
	if err != nil {
		return err
	}
	m, err := client.SelectDecisionModel(typesafe.DecisionModelConfig{Model: os.Getenv("DECISION_MODEL")})
	if err != nil {
		return err
	}
	response, err := m.Decide(ctx, typesafe.DecisionRequest{
		State: json.RawMessage(`{"ticket":"I was charged twice."}`),
		Questions: map[string]typesafe.DecisionQuestion{
			"billing": {Type: "noul", Instructions: json.RawMessage(`"Is the ticket about billing?"`)},
		},
	})
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(response)
}

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	if err := run(ctx); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
