package main

import (
	"github.com/tfukaza/zenloop/examples/internal/example"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/inception"
	"os"
)

func main() {
	client, err := inception.NewClient(inception.ClientConfig{})
	if err != nil {
		example.Run(nil, err)
		return
	}
	clients, err := model.NewClientSet(map[string]model.Client{"inception": client})
	if err != nil {
		example.Run(nil, err)
		return
	}
	example.Run(clients.Select("inception", inception.ModelConfig{Model: os.Getenv("ZENLOOP_MODEL")}))
}
