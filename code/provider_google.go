//go:build zenloop_google || zenloop_all || (!zenloop_openai && !zenloop_anthropic && !zenloop_google && !zenloop_inception && !zenloop_openrouter)

package code

import (
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/google"
)

func init() {
	modelOptions["google"] = func() any { return &google.Options{} }
	clientConstructors["google"] = func(d ClientDefinition) (model.Client, error) {
		return google.NewClient(google.ClientConfig{BaseURL: d.BaseURL, Connection: d.Connection})
	}
	modelConstructors["google"] = func(o ModelDefinition) (model.Config, error) {
		options, err := typedModelOptions[google.Options](o.Options)
		if err != nil {
			return nil, err
		}
		return google.ModelConfig{Options: options, Discovery: o.Discovery, ThinkingLevel: o.ThinkingLevel, Model: o.ID, MaxOutputTokens: o.MaxOutputTokens, InputContextWindowTokens: o.InputContextWindowTokens}, nil
	}
}
