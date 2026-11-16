package main

import (
	"github.com/tfukaza/zenloop/examples/internal/example"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/google"
	"os"
)

func main() {
	client, err := google.NewClient(google.ClientConfig{})
	if err != nil {
		example.Run(nil, err)
		return
	}
	clients, err := model.NewClientSet(map[string]model.Client{"google": client})
	if err != nil {
		example.Run(nil, err)
		return
	}
	example.Run(clients.Select("google", google.ModelConfig{Model: os.Getenv("ZENLOOP_MODEL")}))
}
