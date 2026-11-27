package anthropic_test

import (
	"github.com/tfukaza/zenloop/sdk/provider/anthropic"
)

func bindAnthropicModel(connection anthropic.ClientConfig, config anthropic.ModelConfig) (*anthropic.Model, error) {
	client, err := anthropic.NewClient(connection)
	if err != nil {
		return nil, err
	}
	m, err := client.SelectModel(config)
	if err != nil {
		return nil, err
	}
	return m.(*anthropic.Model), nil
}
