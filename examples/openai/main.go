package main

import (
	"github.com/tfukaza/zenloop/examples/internal/example"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
	"os"
)

func main() {
	client, err := openai.NewClient(openai.ClientConfig{})
	if err != nil {
		example.Run(nil, err)
		return
	}
	example.Run(client.SelectModel(openai.ModelConfig{Model: os.Getenv("ZENLOOP_MODEL")}))
}
