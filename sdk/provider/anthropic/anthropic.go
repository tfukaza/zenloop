// Package anthropic adapts Claude's Messages API using direct HTTP requests.
package anthropic

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/internal/providerutil"
)

// ModelConfig selects typed generation settings, separate from connection credentials.
type ModelConfig struct {
	// Effort selects the provider-native effort or level. Empty uses the provider default.
	Effort string
	// InputContextWindowTokens overrides usable input metadata. Zero uses known
	// official-model limits; custom endpoints and unknown models need an override.
	InputContextWindowTokens int64
	Model                    string
	MaxOutputTokens          int
	Options                  Options
}

// Model is a stateless, concurrent-safe Claude adapter.
type Model struct {
	inputContextWindowTokens int64
	client                   providerutil.HTTP
	name                     string
	strictTools              bool
	maxTokens                int
	options                  map[string]json.RawMessage
	countOptions             map[string]json.RawMessage
	cacheControl             json.RawMessage
}

// New freezes options and constructs a Messages adapter without making requests.
// SelectModel validates and snapshots typed model settings without I/O.
func (c *Client) SelectModel(config model.Config) (model.Model, error) {
	cfg, ok := config.(ModelConfig)
	if !ok {
		return nil, fmt.Errorf("anthropic: invalid model configuration %T", config)
	}
	return c.bind(cfg)
}

func (c *Client) bind(cfg ModelConfig) (*Model, error) {
	connection := c.config.Connection
	baseURL := c.config.BaseURL
	httpClient := c.config.HTTPClient
	if cfg.InputContextWindowTokens < 0 {
		return nil, fmt.Errorf("anthropic: input context window must be nonnegative")
	}
	maxTokens, err := providerutil.Validate(cfg.Model, baseURL, cfg.MaxOutputTokens)
	if err != nil {
		return nil, fmt.Errorf("anthropic: %w", err)
	}
	fields, err := cfg.Options.freeze(maxTokens)
	if err != nil {
		return nil, fmt.Errorf("anthropic: %w", err)
	}
	if err := providerutil.MergeStringOption(fields, cfg.Effort, "output_config", "effort"); err != nil {
		return nil, err
	}
	if baseURL == "" {
		baseURL = "https://api.anthropic.com"
	}
	headers := http.Header{"Anthropic-Version": []string{"2026-10-21"}}
	betas := append([]string(nil), cfg.Options.Betas...)
	var thinking ThinkingOptions
	if data := fields["thinking"]; data != nil {
		_ = json.Unmarshal(data, &thinking)
	}
	if thinking.Display == "updates" {
		betas = append(betas, "thinking-display-updates-2026-08-18")
	}
	if thinking.BlockBinding != nil {
		betas = append(betas, "thinking-binding-controls-2026-08-01")
	}
	if len(betas) > 0 {
		headers.Set("Anthropic-Beta", strings.Join(betas, ","))
	}
	cacheControl := fields["cache_control"]
	delete(fields, "cache_control")
	countOptions := make(map[string]json.RawMessage)
	for _, key := range []string{"thinking", "tool_choice", "output_config", "system"} {
		if value, ok := fields[key]; ok {
			countOptions[key] = value
		}
	}
	return &Model{
		inputContextWindowTokens: providerutil.ModelInputWindow("anthropic", cfg.Model, baseURL, "https://api.anthropic.com", cfg.InputContextWindowTokens, maxTokens),
		client:                   providerutil.HTTP{BaseURL: baseURL, Connection: connection, Provider: "anthropic", Client: httpClient, Headers: headers},
		name:                     cfg.Model,
		strictTools:              cfg.Options.StrictTools != nil && *cfg.Options.StrictTools,
		maxTokens:                maxTokens,
		options:                  fields,
		countOptions:             countOptions,
		cacheControl:             cacheControl,
	}, nil
}

// ModelID returns the configured model identifier without performing I/O.
func (m *Model) ModelID() string { return m.name }

// Generate sends the complete client-managed conversation in one Messages call.
func (m *Model) Generate(ctx context.Context, req model.Request) (model.Response, error) {
	fields, persistentMessages, err := m.input(req)
	if err != nil {
		return model.Response{}, err
	}
	fields["max_tokens"] = m.maxTokens
	m.applyPromptCache(fields, req.RequestOnlyMessages().Len() > 0, persistentMessages)
	body, err := m.client.Post(ctx, "v1/messages", fields, m.options)
	if err != nil {
		return model.Response{}, err
	}
	return m.response(body)
}

// CountInputTokens counts the complete native input without generating output.
func (m *Model) CountInputTokens(ctx context.Context, req model.Request) (model.TokenCount, error) {
	fields, _, err := m.input(req)
	if err != nil {
		return model.TokenCount{}, err
	}
	body, err := m.client.Post(ctx, "v1/messages/count_tokens", fields, m.countOptions)
	if err != nil {
		return model.TokenCount{}, err
	}
	var raw struct {
		InputTokens json.RawMessage `json:"input_tokens"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return model.TokenCount{}, fmt.Errorf("anthropic: decode token count: %w", err)
	}
	count := providerutil.Counter(raw.InputTokens)
	if count == nil || *count < 0 {
		return model.TokenCount{}, fmt.Errorf("anthropic: counting response requires nonnegative input_tokens")
	}
	return model.TokenCount{Known: true, Tokens: *count, Provider: "anthropic", Model: m.name, Source: "counting_endpoint", Accuracy: "estimate"}, nil
}

var _ model.Model = (*Model)(nil)
var _ model.InputTokenCounter = (*Model)(nil)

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
func (*Client) ProviderID() string { return "anthropic" }

// ProviderID identifies the typed model configuration's provider.
func (ModelConfig) ProviderID() string { return "anthropic" }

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
			return nil, fmt.Errorf("gateway URL is missing for anthropic")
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
func (m *Model) ProviderID() string { return "anthropic" }
