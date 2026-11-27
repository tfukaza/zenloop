package main

import (
	"github.com/tfukaza/zenloop/examples/internal/example"
	"github.com/tfukaza/zenloop/sdk/provider/openrouter"
	"os"
)

func main() {
	client, err := openrouter.NewClient(openrouter.ClientConfig{})
	if err != nil {
		example.Run(nil, err)
		return
	}
	example.Run(client.SelectModel(openrouter.ModelConfig{Model: os.Getenv("ZENLOOP_MODEL")}))
}
