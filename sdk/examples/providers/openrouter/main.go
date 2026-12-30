// Command openrouter runs the shared single-provider agent on an OpenRouter model. It reads
// the model ID from ZENLOOP_MODEL and the prompt from stdin.
package main

import (
	"os"

	"github.com/tfukaza/zenloop/sdk/examples/providers/internal/example"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/openrouter"
)

func main() {
	client, err := openrouter.NewClient(openrouter.ClientConfig{Connection: provider.EnvironmentConnection()})
	if err != nil {
		example.Run(nil, err)
		return
	}
	example.Run(client.SelectModel(openrouter.ModelConfig{Model: os.Getenv("ZENLOOP_MODEL")}))
}
