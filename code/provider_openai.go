//go:build zenloop_openai || zenloop_all || (!zenloop_openai && !zenloop_anthropic && !zenloop_google && !zenloop_inception && !zenloop_openrouter)

package code

import (
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
)

func init() {
	modelOptions["openai"] = func() any { return &openai.Options{} }
	clientConstructors["openai"] = func(d ClientDefinition) (model.Client, error) {
		return openai.NewClient(openai.WithEnvironment(openai.ClientConfig{BaseURL: d.BaseURL, Connection: d.Connection}))
	}
	modelConstructors["openai"] = func(o ModelDefinition) (model.Config, error) {
		options, err := typedModelOptions[openai.Options](o.Options)
		if err != nil {
			return nil, err
		}
		return openai.ModelConfig{Options: options, Discovery: o.Discovery, ReasoningEffort: o.ReasoningEffort, Model: o.ID, MaxOutputTokens: o.MaxOutputTokens, InputContextWindowTokens: o.InputContextWindowTokens}, nil
	}
}
