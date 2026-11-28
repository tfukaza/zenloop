package main

import (
	"github.com/tfukaza/zenloop/sdk/examples/internal/example"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/google"
	"os"
)

func main() {
	client, err := google.NewClient(google.ClientConfig{Connection: provider.EnvironmentConnection()})
	if err != nil {
		example.Run(nil, err)
		return
	}
	example.Run(client.SelectModel(google.ModelConfig{Model: os.Getenv("ZENLOOP_MODEL")}))
}
