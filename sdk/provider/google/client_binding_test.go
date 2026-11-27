package google_test

import (
	"github.com/tfukaza/zenloop/sdk/provider/google"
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
