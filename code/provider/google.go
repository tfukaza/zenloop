//go:build zenloop_google || zenloop_all || (!zenloop_openai && !zenloop_anthropic && !zenloop_google && !zenloop_inception && !zenloop_openrouter)

package provider

import (
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/google"
)

func init() {
	register("google",
		func(baseURL string, connection provider.ConnectionConfig) (model.Client, error) {
			return google.NewClient(google.ClientConfig{BaseURL: baseURL, Connection: connection})
		},
		func(settings ModelSettings, options google.Options) google.ModelConfig {
			return google.ModelConfig{
				Options:                  options,
				Discovery:                settings.Discovery,
				ThinkingLevel:            settings.ThinkingLevel,
				Model:                    settings.ID,
				MaxOutputTokens:          settings.MaxOutputTokens,
				InputContextWindowTokens: settings.InputContextWindowTokens,
			}
		},
	)
}
