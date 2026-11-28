// Package resourceprobe implements deterministic, headless resource workloads.
// It is measurement tooling, not part of the SDK API. Messaging is inspired by
// https://github.com/Kaleado/nqueue and https://github.com/Kaleado/nchat.
package resourceprobe

import (
	"fmt"
	"net/http"

	"github.com/tfukaza/zenloop/sdk/credential"
	"github.com/tfukaza/zenloop/sdk/model"
	connection "github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/anthropic"
	"github.com/tfukaza/zenloop/sdk/provider/google"
	"github.com/tfukaza/zenloop/sdk/provider/inception"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
)

// Model constructs a real adapter with synthetic credentials and an explicit local endpoint.
func Model(provider, identity, baseURL string, client *http.Client) (model.Model, error) {
	source := connection.ConnectionConfig{Credential: credential.Config{Source: credential.Environment, Variable: "ZENLOOP_RESOURCEPROBE_KEY"}}
	var adapter model.Client
	var config model.Config
	var err error
	switch provider {
	case "openai":
		adapter, err = openai.NewClient(openai.ClientConfig{Connection: source, BaseURL: baseURL + "/v1", HTTPClient: client})
		config = openai.ModelConfig{Model: identity}
	case "anthropic":
		adapter, err = anthropic.NewClient(anthropic.ClientConfig{Connection: source, BaseURL: baseURL, HTTPClient: client})
		config = anthropic.ModelConfig{Model: identity}
	case "google":
		adapter, err = google.NewClient(google.ClientConfig{Connection: source, BaseURL: baseURL, HTTPClient: client})
		config = google.ModelConfig{Model: identity}
	case "inception":
		adapter, err = inception.NewClient(inception.ClientConfig{Connection: source, BaseURL: baseURL + "/v1", HTTPClient: client})
		config = inception.ModelConfig{Model: identity}
	default:
		return nil, fmt.Errorf("unknown provider %q", provider)
	}
	if err != nil {
		return nil, err
	}
	return adapter.SelectModel(config)
}
