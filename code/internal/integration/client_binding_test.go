package integration_test

import (
	"github.com/tfukaza/zenloop/sdk/provider/anthropic"
	"github.com/tfukaza/zenloop/sdk/provider/google"
	"github.com/tfukaza/zenloop/sdk/provider/inception"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
)

func bindGoogleModel(connection google.ClientConfig, config google.ModelConfig) (*google.Model, error) {
	client, err := google.NewClient(connection)
	if err != nil {
		return nil, err
	}
	m, err := client.SelectModel(config)
	if err != nil {
		return nil, err
	}
	return m.(*google.Model), nil
}
func bindInceptionModel(connection inception.ClientConfig, config inception.ModelConfig) (*inception.Model, error) {
	client, err := inception.NewClient(connection)
	if err != nil {
		return nil, err
	}
	m, err := client.SelectModel(config)
	if err != nil {
		return nil, err
	}
	return m.(*inception.Model), nil
}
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
