// Command inception runs the shared single-provider agent on an Inception model. It reads
// the model ID from ZENLOOP_MODEL and the prompt from stdin.
package main

import (
	"os"

	"github.com/tfukaza/zenloop/sdk/examples/providers/internal/example"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/inception"
)

func main() {
	client, err := inception.NewClient(inception.ClientConfig{Connection: provider.EnvironmentConnection()})
	if err != nil {
		example.Run(nil, err)
		return
	}
	example.Run(client.SelectModel(inception.ModelConfig{Model: os.Getenv("ZENLOOP_MODEL")}))
}
