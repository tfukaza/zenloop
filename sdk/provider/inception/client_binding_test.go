package inception_test

import (
	"github.com/tfukaza/zenloop/sdk/provider/inception"
)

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
