package provider_test

import (
	"testing"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/anthropic"
	"github.com/tfukaza/zenloop/sdk/provider/google"
	"github.com/tfukaza/zenloop/sdk/provider/inception"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
)

func TestConfiguredModelID(t *testing.T) {
	for _, tc := range []struct {
		name   string
		create func(string) (model.Model, error)
	}{
		{"openai", func(id string) (model.Model, error) {
			return bindOpenAIModel(openai.ClientConfig{Connection: provider.EnvironmentConnection()}, openai.ModelConfig{Model: id})
		}},
		{"anthropic", func(id string) (model.Model, error) {
			return bindAnthropicModel(anthropic.ClientConfig{Connection: provider.EnvironmentConnection()}, anthropic.ModelConfig{Model: id})
		}},
		{"google", func(id string) (model.Model, error) {
			return bindGoogleModel(google.ClientConfig{Connection: provider.EnvironmentConnection()}, google.ModelConfig{Model: id})
		}},
		{"inception", func(id string) (model.Model, error) {
			return bindInceptionModel(inception.ClientConfig{Connection: provider.EnvironmentConnection()}, inception.ModelConfig{Model: id})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := tc.name + "/configured-model"
			m, err := tc.create(id)
			if err != nil {
				t.Fatal(err)
			}
			if m.ModelID() != id {
				t.Fatalf("ModelID=%q, want %q", m.ModelID(), id)
			}
		})
	}
}
