// Package google adapts the stateless Gemini Interactions API over HTTP.
package google

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/internal/providerutil"
)

// ModelConfig selects typed generation settings, separate from connection credentials.
type ModelConfig struct {
	// ThinkingLevel selects the provider-native effort or level. Empty uses the provider default.
	ThinkingLevel string
	// InputContextWindowTokens overrides usable input metadata. Zero uses known
	// official-model limits; custom endpoints and unknown models need an override.
	InputContextWindowTokens int64
	Model                    string
	MaxOutputTokens          int
	Options                  Options
}

// Model is safe for concurrent calls and retains no conversation state.
type Model struct {
	inputContextWindowTokens int64
	client                   providerutil.HTTP
	name                     string
	options                  map[string]json.RawMessage
}

// New snapshots configuration. An omitted source checks environment variables, then the keychain.
// SelectModel validates and snapshots typed model settings without I/O.
func (c *Client) SelectModel(config model.Config) (model.Model, error) {
	cfg, ok := config.(ModelConfig)
	if !ok {
		return nil, fmt.Errorf("google: invalid model configuration %T", config)
	}
	return c.bind(cfg)
}

func (c *Client) bind(cfg ModelConfig) (*Model, error) {
	connection := c.config.Connection
	baseURL := c.config.BaseURL
	httpClient := c.config.HTTPClient
	if cfg.InputContextWindowTokens < 0 {
		return nil, fmt.Errorf("google: input context window must be nonnegative")
	}
	maxTokens, err := providerutil.Validate(cfg.Model, baseURL, cfg.MaxOutputTokens)
	if err != nil {
		return nil, fmt.Errorf("google: %w", err)
	}
	fields, err := cfg.Options.freeze()
	if err != nil {
		return nil, fmt.Errorf("google: %w", err)
	}
	if err := providerutil.MergeStringOption(fields, cfg.ThinkingLevel, "generation_config", "thinking_level"); err != nil {
		return nil, err
	}
	generation := providerutil.DecodeObject(fields["generation_config"])
	if generation == nil {
		generation = map[string]json.RawMessage{}
	}
	generation["max_output_tokens"], _ = json.Marshal(maxTokens)
	fields["generation_config"], err = json.Marshal(generation)
	if err != nil {
		return nil, fmt.Errorf("google: %w", err)
	}
	if baseURL == "" {
		baseURL = "https://generativelanguage.googleapis.com"
	}
	return &Model{inputContextWindowTokens: providerutil.ModelInputWindow("google", cfg.Model, baseURL, "https://generativelanguage.googleapis.com", cfg.InputContextWindowTokens, maxTokens),
		client: providerutil.HTTP{BaseURL: baseURL, Connection: connection, Provider: "google", Client: httpClient},
		name:   cfg.Model, options: fields,
	}, nil
}

// ModelID returns the configured model identifier without performing I/O.
func (m *Model) ModelID() string { return m.name }

// Generate sends the complete working context without server-managed state.
func (m *Model) Generate(ctx context.Context, req model.Request) (model.Response, error) {
	fields, err := m.input(req)
	if err != nil {
		return model.Response{}, err
	}
	body, err := m.client.Post(ctx, "v1beta/interactions", fields, m.options)
	if err != nil {
		return model.Response{}, err
	}
	return m.response(body)
}

var _ model.Model = (*Model)(nil)

// CountInputTokens cannot count opaque Interactions replay through another API.
func (m *Model) CountInputTokens(context.Context, model.Request) (model.TokenCount, error) {
	return model.TokenCount{}, model.ErrTokenCountingUnsupported
}

// InputContextWindow returns usable input tokens without I/O, or zero if unknown.
// This metadata does not enable SDK compaction.
func (m *Model) InputContextWindow() int64 { return m.inputContextWindowTokens }

// ConnectionConfig returns an owned snapshot of this model's connection policy.
func (m *Model) ConnectionConfig() provider.ConnectionConfig { return m.client.Connection.Clone() }

// ClientConfig configures reusable transport and authentication, separate from models.
type ClientConfig struct {
	BaseURL    string
	HTTPClient *http.Client
	Connection provider.ConnectionConfig
}

// Client owns immutable connection settings. It supports concurrent use.
type Client struct{ config ClientConfig }

// ProviderID identifies the native protocol.
func (*Client) ProviderID() string { return "google" }

// ProviderID identifies the typed model configuration's provider.
func (ModelConfig) ProviderID() string { return "google" }

// NewClient snapshots connection settings without retrieving secrets or making requests.
func NewClient(cfg ClientConfig) (*Client, error) {
	connection := cfg.Connection
	baseURL := cfg.BaseURL

	if err := connection.Validate(); err != nil {
		return nil, err
	}
	connection = connection.Clone()
	if connection.Gateway != nil {
		if baseURL != "" {
			return nil, fmt.Errorf("gateway mode forbids base URL overrides")
		}
		baseURL = connection.Gateway.URL
		if baseURL == "" {
			return nil, fmt.Errorf("gateway URL is missing for google")
		}
	}
	if _, err := providerutil.Validate("client-validation", baseURL, 1); err != nil {
		return nil, err
	}
	cfg.Connection = connection
	cfg.BaseURL = baseURL
	return &Client{config: cfg}, nil
}

// ConnectionConfig returns an owned connection snapshot without retrieving credentials.
func (c *Client) ConnectionConfig() provider.ConnectionConfig { return c.config.Connection.Clone() }

// ProviderID identifies the model adapter without reading credentials.
func (m *Model) ProviderID() string { return "google" }
