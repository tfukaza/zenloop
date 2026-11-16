package main

import (
	"github.com/tfukaza/zenloop/examples/internal/example"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
	"os"
)

func main() {
	client, err := openai.NewClient(openai.ClientConfig{})
	if err != nil {
		example.Run(nil, err)
		return
	}
	clients, err := model.NewClientSet(map[string]model.Client{"openai": client})
	if err != nil {
		example.Run(nil, err)
		return
	}
	example.Run(clients.Select("openai", openai.ModelConfig{Model: os.Getenv("ZENLOOP_MODEL")}))
}
