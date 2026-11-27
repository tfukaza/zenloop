//go:build zenloop_inception || zenloop_all || (!zenloop_openai && !zenloop_anthropic && !zenloop_google && !zenloop_inception && !zenloop_openrouter)

package code

import (
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/inception"
)

func init() {
	modelOptions["inception"] = func() any { return &inception.Options{} }
	clientConstructors["inception"] = func(d ClientDefinition) (model.Client, error) {
		return inception.NewClient(inception.ClientConfig{BaseURL: d.BaseURL, Connection: d.Connection})
	}
	modelConstructors["inception"] = func(o ModelDefinition) (model.Config, error) {
		options, err := typedModelOptions[inception.Options](o.Options)
		if err != nil {
			return nil, err
		}
		return inception.ModelConfig{Options: options, ReasoningEffort: o.ReasoningEffort, Model: o.ID, MaxOutputTokens: o.MaxOutputTokens, InputContextWindowTokens: o.InputContextWindowTokens}, nil
	}
}
