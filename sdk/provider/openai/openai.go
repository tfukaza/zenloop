// Package openai adapts the OpenAI Responses HTTP API. Importing this
// package selects OpenAI; neither the core nor other adapters import it.
package openai

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/internal/providerutil"
)

// ModelConfig selects typed generation settings, separate from connection credentials.
type ModelConfig struct {
	// ReasoningEffort selects the provider-native effort or level. Empty uses the provider default.
	ReasoningEffort string
	// InputContextWindowTokens overrides usable input metadata. Zero uses known
	// official-model limits; custom endpoints and unknown models need an override.
	InputContextWindowTokens int64
	Model                    string
	MaxOutputTokens          int
	Options                  Options
}

type Model struct {
	inputContextWindowTokens int64
	client                   providerutil.HTTP
	name                     string
	strictTools              bool
	maxTokens                int
	options                  map[string]json.RawMessage
	countOptions             map[string]json.RawMessage
}

// SelectModel validates and snapshots typed model settings without I/O.
func (c *Client) SelectModel(config model.Config) (model.Model, error) {
	cfg, ok := config.(ModelConfig)
	if !ok {
		return nil, fmt.Errorf("openai: invalid model configuration %T", config)
	}
	return c.bind(cfg)
}

func (c *Client) bind(cfg ModelConfig) (*Model, error) {
	connection := c.config.Connection
	baseURL := c.config.BaseURL
	httpClient := c.config.HTTPClient
	if cfg.InputContextWindowTokens < 0 {
		return nil, fmt.Errorf("openai: input context window must be nonnegative")
	}
	maxTokens, err := providerutil.Validate(cfg.Model, baseURL, cfg.MaxOutputTokens)
	if err != nil {
		return nil, fmt.Errorf("openai: %w", err)
	}
	fields, err := cfg.Options.freeze()
	if err != nil {
		return nil, fmt.Errorf("openai: %w", err)
	}
	if err := providerutil.MergeStringOption(fields, cfg.ReasoningEffort, "reasoning", "effort"); err != nil {
		return nil, err
	}
	if baseURL == "" {
		baseURL = "https://api.openai.com/v1"
	}
	headers := c.headers
	wire := providerutil.HTTP{BaseURL: baseURL, Connection: connection, Provider: "openai", Client: httpClient, Headers: headers}

	countFields := map[string]json.RawMessage{}
	for _, key := range []string{"parallel_tool_calls", "text", "tool_choice", "reasoning", "truncation"} {
		if value, ok := fields[key]; ok {
			countFields[key] = value
		}
	}
	return &Model{inputContextWindowTokens: providerutil.ModelInputWindow("openai", cfg.Model, baseURL, "https://api.openai.com/v1", cfg.InputContextWindowTokens, maxTokens), client: wire, name: cfg.Model, strictTools: cfg.Options.StrictTools != nil && *cfg.Options.StrictTools,
		maxTokens: maxTokens, options: fields, countOptions: countFields}, nil
}

// ModelID returns the configured model identifier without performing I/O.
func (m *Model) ModelID() string { return m.name }

func (m *Model) Generate(ctx context.Context, req model.Request) (model.Response, error) {
	fields, err := m.input(req)
	if err != nil {
		return model.Response{}, err
	}
	fields["store"] = false
	fields["max_output_tokens"] = m.maxTokens
	fields["include"] = []string{"reasoning.encrypted_content"}
	body, err := m.client.Post(ctx, "responses", fields, m.options)
	if err != nil {
		return model.Response{}, err
	}
	return m.response(body)
}

var _ model.Model = (*Model)(nil)

// CountInputTokens counts the complete native input without generating output.
func (m *Model) CountInputTokens(ctx context.Context, req model.Request) (model.TokenCount, error) {
	fields, err := m.input(req)
	if err != nil {
		return model.TokenCount{}, err
	}
	body, err := m.client.Post(ctx, "responses/input_tokens", fields, m.countOptions)
	if err != nil {
		return model.TokenCount{}, err
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		return model.TokenCount{}, fmt.Errorf("openai: decode count: %w", err)
	}
	count := providerutil.Counter(raw["input_tokens"])
	if count == nil || *count < 0 {
		return model.TokenCount{}, fmt.Errorf("openai: counting response requires nonnegative input_tokens")
	}
	return model.TokenCount{Known: true, Tokens: *count, Provider: "openai", Model: m.name, Source: "counting_endpoint", Accuracy: "exact"}, nil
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
	Headers    http.Header
}

// Client owns immutable connection settings. It supports concurrent use.
type Client struct {
	config  ClientConfig
	headers http.Header
}

// ProviderID identifies the native protocol.
func (*Client) ProviderID() string { return "openai" }

// ProviderID identifies the typed model configuration's provider.
func (ModelConfig) ProviderID() string { return "openai" }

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
			return nil, fmt.Errorf("gateway URL is missing for openai")
		}
	}
	if _, err := providerutil.Validate("client-validation", baseURL, 1); err != nil {
		return nil, err
	}
	cfg.Connection = connection
	cfg.BaseURL = baseURL
	headers := cfg.Headers.Clone()
	headers.Del("Authorization")
	if connection.Gateway != nil {
		headers = nil
	}
	return &Client{config: cfg, headers: headers}, nil
}

// WithEnvironment applies OpenAI's optional host endpoint and header variables.
func WithEnvironment(cfg ClientConfig) ClientConfig {
	if cfg.Connection.Gateway != nil {
		return cfg
	}
	if cfg.BaseURL == "" {
		cfg.BaseURL = os.Getenv("OPENAI_BASE_URL")
	}
	headers := http.Header{}
	if org, ok := os.LookupEnv("OPENAI_ORG_ID"); ok {
		headers.Set("OpenAI-Organization", org)
	}
	if project, ok := os.LookupEnv("OPENAI_PROJECT_ID"); ok {
		headers.Set("OpenAI-Project", project)
	}
	for _, line := range strings.Split(os.Getenv("OPENAI_CUSTOM_HEADERS"), "\n") {
		if key, value, ok := strings.Cut(line, ":"); ok {
			headers.Set(strings.TrimSpace(key), strings.TrimSpace(value))
		}
	}
	for name, values := range cfg.Headers {
		headers[http.CanonicalHeaderKey(name)] = append([]string(nil), values...)
	}
	cfg.Headers = headers
	return cfg
}

// ConnectionConfig returns an owned connection snapshot without retrieving credentials.
func (c *Client) ConnectionConfig() provider.ConnectionConfig { return c.config.Connection.Clone() }

// ProviderID identifies the model adapter without reading credentials.
func (m *Model) ProviderID() string { return "openai" }
