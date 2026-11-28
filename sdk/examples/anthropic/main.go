package main

import (
	"github.com/tfukaza/zenloop/sdk/examples/internal/example"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/anthropic"
	"os"
)

func main() {
	client, err := anthropic.NewClient(anthropic.ClientConfig{Connection: provider.EnvironmentConnection()})
	if err != nil {
		example.Run(nil, err)
		return
	}
	example.Run(client.SelectModel(anthropic.ModelConfig{Model: os.Getenv("ZENLOOP_MODEL")}))
}
