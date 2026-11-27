package openai_test

import (
	"github.com/tfukaza/zenloop/sdk/provider/openai"
)

func bindOpenAIModel(connection openai.ClientConfig, config openai.ModelConfig) (*openai.Model, error) {
	client, err := openai.NewClient(connection)
	if err != nil {
		return nil, err
	}
	m, err := client.SelectModel(config)
	if err != nil {
		return nil, err
	}
	return m.(*openai.Model), nil
}
