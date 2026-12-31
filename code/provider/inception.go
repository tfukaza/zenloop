//go:build zenloop_inception || zenloop_all || (!zenloop_openai && !zenloop_anthropic && !zenloop_google && !zenloop_inception && !zenloop_openrouter)

package provider

import (
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/inception"
)

func init() {
	register("inception",
		func(baseURL string, connection provider.ConnectionConfig) (model.Client, error) {
			return inception.NewClient(inception.ClientConfig{BaseURL: baseURL, Connection: connection})
		},
		func(settings ModelSettings, options inception.Options) inception.ModelConfig {
			return inception.ModelConfig{
				Options:                  options,
				Discovery:                settings.Discovery,
				ReasoningEffort:          settings.ReasoningEffort,
				Model:                    settings.ID,
				MaxOutputTokens:          settings.MaxOutputTokens,
				InputContextWindowTokens: settings.InputContextWindowTokens,
			}
		},
	)
}
