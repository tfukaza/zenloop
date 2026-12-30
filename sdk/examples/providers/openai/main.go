// Command openai runs the shared single-provider agent on an OpenAI model. It reads
// the model ID from ZENLOOP_MODEL and the prompt from stdin.
package main

import (
	"os"

	"github.com/tfukaza/zenloop/sdk/examples/providers/internal/example"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
)

func main() {
	client, err := openai.NewClient(openai.ClientConfig{Connection: provider.EnvironmentConnection()})
	if err != nil {
		example.Run(nil, err)
		return
	}
	example.Run(client.SelectModel(openai.ModelConfig{Model: os.Getenv("ZENLOOP_MODEL")}))
}
