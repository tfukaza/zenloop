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

func TestAdapterInputContextWindows(t *testing.T) {
	t.Setenv("OPENAI_BASE_URL", "")
	for _, tc := range []struct {
		name string
		new  func() (model.Model, error)
		want int64
	}{
		{"openai shared", func() (model.Model, error) {
			return bindOpenAIModel(openai.ClientConfig{Connection: provider.EnvironmentConnection()}, openai.ModelConfig{Model: "gpt-5", MaxOutputTokens: 4096})
		}, 395904},
		{"openai dated", func() (model.Model, error) {
			return bindOpenAIModel(openai.ClientConfig{Connection: provider.EnvironmentConnection()}, openai.ModelConfig{Model: "gpt-5-2025-08-07", MaxOutputTokens: 4096})
		}, 395904},
		{"anthropic shared", func() (model.Model, error) {
			return bindAnthropicModel(anthropic.ClientConfig{Connection: provider.EnvironmentConnection()}, anthropic.ModelConfig{Model: "claude-sonnet-4-6", MaxOutputTokens: 4096})
		}, 995904},
		{"gemini input only", func() (model.Model, error) {
			return bindGoogleModel(google.ClientConfig{Connection: provider.EnvironmentConnection()}, google.ModelConfig{Model: "gemini-2.5-flash", MaxOutputTokens: 4096})
		}, 1048576},
		{"mercury shared", func() (model.Model, error) {
			return bindInceptionModel(inception.ClientConfig{Connection: provider.EnvironmentConnection()}, inception.ModelConfig{Model: "mercury-2", MaxOutputTokens: 4096})
		}, 123904},
		{"custom endpoint unknown", func() (model.Model, error) {
			return bindOpenAIModel(openai.ClientConfig{Connection: provider.EnvironmentConnection(), BaseURL: "https://custom.invalid/v1"}, openai.ModelConfig{Model: "gpt-5"})
		}, 0},
		{"custom endpoint override", func() (model.Model, error) {
			return bindOpenAIModel(openai.ClientConfig{Connection: provider.EnvironmentConnection(), BaseURL: "https://custom.invalid/v1"}, openai.ModelConfig{Model: "gpt-5", InputContextWindowTokens: 12000})
		}, 12000},
		{"unknown model", func() (model.Model, error) {
			return bindAnthropicModel(anthropic.ClientConfig{Connection: provider.EnvironmentConnection()}, anthropic.ModelConfig{Model: "custom-model"})
		}, 0},
		{"similar prefix unknown", func() (model.Model, error) {
			return bindOpenAIModel(openai.ClientConfig{Connection: provider.EnvironmentConnection()}, openai.ModelConfig{Model: "gpt-5-custom"})
		}, 0},
		{"output fills shared context", func() (model.Model, error) {
			return bindOpenAIModel(openai.ClientConfig{Connection: provider.EnvironmentConnection()}, openai.ModelConfig{Model: "gpt-5", MaxOutputTokens: 400000})
		}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, err := tc.new()
			if err != nil {
				t.Fatal(err)
			}
			if got := m.(model.InputContextWindow).InputContextWindow(); got != tc.want {
				t.Fatalf("input window=%d want %d", got, tc.want)
			}
		})
	}
	for _, new := range []func() (model.Model, error){
		func() (model.Model, error) {
			return bindOpenAIModel(openai.ClientConfig{Connection: provider.EnvironmentConnection()}, openai.ModelConfig{Model: "gpt-5", InputContextWindowTokens: -1})
		},
		func() (model.Model, error) {
			return bindAnthropicModel(anthropic.ClientConfig{Connection: provider.EnvironmentConnection()}, anthropic.ModelConfig{Model: "claude-sonnet-4-6", InputContextWindowTokens: -1})
		},
		func() (model.Model, error) {
			return bindGoogleModel(google.ClientConfig{Connection: provider.EnvironmentConnection()}, google.ModelConfig{Model: "gemini-2.5-flash", InputContextWindowTokens: -1})
		},
		func() (model.Model, error) {
			return bindInceptionModel(inception.ClientConfig{Connection: provider.EnvironmentConnection()}, inception.ModelConfig{Model: "mercury-2", InputContextWindowTokens: -1})
		},
	} {
		if _, err := new(); err == nil {
			t.Fatal("negative model input metadata accepted")
		}
	}
}
