//go:build zenloop_openrouter || zenloop_all || (!zenloop_openai && !zenloop_anthropic && !zenloop_google && !zenloop_inception && !zenloop_openrouter)

package provider

import (
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/openrouter"
)

func init() {
	register("openrouter",
		func(baseURL string, connection provider.ConnectionConfig) (model.Client, error) {
			return openrouter.NewClient(openrouter.ClientConfig{BaseURL: baseURL, Connection: connection})
		},
		func(settings ModelSettings, options openrouter.Options) openrouter.ModelConfig {
			return openrouter.ModelConfig{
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
