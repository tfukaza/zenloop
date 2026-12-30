//go:build zenloop_openai || zenloop_all || (!zenloop_openai && !zenloop_anthropic && !zenloop_google && !zenloop_inception && !zenloop_openrouter)

package provider

import (
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
)

func init() {
	register("openai",
		func(baseURL string, connection provider.ConnectionConfig) (model.Client, error) {
			return openai.NewClient(openai.WithEnvironment(openai.ClientConfig{BaseURL: baseURL, Connection: connection}))
		},
		func(settings ModelSettings, options openai.Options) openai.ModelConfig {
			return openai.ModelConfig{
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
