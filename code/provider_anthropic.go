//go:build zenloop_anthropic || zenloop_all || (!zenloop_openai && !zenloop_anthropic && !zenloop_google && !zenloop_inception && !zenloop_openrouter)

package code

import (
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/anthropic"
)

func init() {
	modelOptions["anthropic"] = func() any { return &anthropic.Options{} }
	clientConstructors["anthropic"] = func(d ClientDefinition) (model.Client, error) {
		return anthropic.NewClient(anthropic.ClientConfig{BaseURL: d.BaseURL, Connection: d.Connection})
	}
	modelConstructors["anthropic"] = func(o ModelDefinition) (model.Config, error) {
		options, err := typedModelOptions[anthropic.Options](o.Options)
		if err != nil {
			return nil, err
		}
		return anthropic.ModelConfig{Options: options, Discovery: o.Discovery, Effort: o.Effort, Model: o.ID, MaxOutputTokens: o.MaxOutputTokens, InputContextWindowTokens: o.InputContextWindowTokens}, nil
	}
}
