package main

import (
	"github.com/tfukaza/zenloop/sdk/examples/internal/example"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/inception"
	"os"
)

func main() {
	client, err := inception.NewClient(inception.ClientConfig{Connection: provider.EnvironmentConnection()})
	if err != nil {
		example.Run(nil, err)
		return
	}
	example.Run(client.SelectModel(inception.ModelConfig{Model: os.Getenv("ZENLOOP_MODEL")}))
}
