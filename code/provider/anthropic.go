//go:build zenloop_anthropic || zenloop_all || (!zenloop_openai && !zenloop_anthropic && !zenloop_google && !zenloop_inception && !zenloop_openrouter)

package provider

import (
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/anthropic"
)

func init() {
	register("anthropic",
		func(baseURL string, connection provider.ConnectionConfig) (model.Client, error) {
			return anthropic.NewClient(anthropic.ClientConfig{BaseURL: baseURL, Connection: connection})
		},
		func(settings ModelSettings, options anthropic.Options) anthropic.ModelConfig {
			return anthropic.ModelConfig{
				Options:                  options,
				Discovery:                settings.Discovery,
				Effort:                   settings.Effort,
				Model:                    settings.ID,
				MaxOutputTokens:          settings.MaxOutputTokens,
				InputContextWindowTokens: settings.InputContextWindowTokens,
			}
		},
	)
}
