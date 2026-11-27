package main

import (
	"github.com/tfukaza/zenloop/examples/internal/example"
	"github.com/tfukaza/zenloop/sdk/provider/anthropic"
	"os"
)

func main() {
	client, err := anthropic.NewClient(anthropic.ClientConfig{})
	if err != nil {
		example.Run(nil, err)
		return
	}
	example.Run(client.SelectModel(anthropic.ModelConfig{Model: os.Getenv("ZENLOOP_MODEL")}))
}
