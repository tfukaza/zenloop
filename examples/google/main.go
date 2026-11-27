package main

import (
	"github.com/tfukaza/zenloop/examples/internal/example"
	"github.com/tfukaza/zenloop/sdk/provider/google"
	"os"
)

func main() {
	client, err := google.NewClient(google.ClientConfig{})
	if err != nil {
		example.Run(nil, err)
		return
	}
	example.Run(client.SelectModel(google.ModelConfig{Model: os.Getenv("ZENLOOP_MODEL")}))
}
