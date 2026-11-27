//go:build zenloop_openrouter || zenloop_all || (!zenloop_openai && !zenloop_anthropic && !zenloop_google && !zenloop_inception && !zenloop_openrouter)

package code

import (
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/openrouter"
)

func init() {
	modelOptions["openrouter"] = func() any { return &openrouter.Options{} }
	clientConstructors["openrouter"] = func(d ClientDefinition) (model.Client, error) {
		return openrouter.NewClient(openrouter.ClientConfig{BaseURL: d.BaseURL, Connection: d.Connection})
	}
	modelConstructors["openrouter"] = func(o ModelDefinition) (model.Config, error) {
		options, err := typedModelOptions[openrouter.Options](o.Options)
		if err != nil {
			return nil, err
		}
		return openrouter.ModelConfig{Options: options, ReasoningEffort: o.ReasoningEffort, Model: o.ID, MaxOutputTokens: o.MaxOutputTokens, InputContextWindowTokens: o.InputContextWindowTokens}, nil
	}
}
