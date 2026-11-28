package main

import (
	"github.com/tfukaza/zenloop/sdk/examples/internal/example"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
	"os"
)

func main() {
	client, err := openai.NewClient(openai.ClientConfig{Connection: provider.EnvironmentConnection()})
	if err != nil {
		example.Run(nil, err)
		return
	}
	example.Run(client.SelectModel(openai.ModelConfig{Model: os.Getenv("ZENLOOP_MODEL")}))
}
