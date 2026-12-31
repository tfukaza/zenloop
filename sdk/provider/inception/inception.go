// Package inception adapts Inception's Mercury Chat Completions API over HTTP.
package inception

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/internal/chatcompletions"
	"github.com/tfukaza/zenloop/sdk/provider/internal/conversation"
	"github.com/tfukaza/zenloop/sdk/provider/internal/wire"
)

const (
	providerID      = "inception"
	officialBaseURL = "https://api.inceptionlabs.ai/v1"
)

// ModelConfig selects typed generation settings, separate from connection credentials.
type ModelConfig struct {
	// ReasoningEffort selects native reasoning effort. Empty uses the provider default.
	ReasoningEffort string
	// InputContextWindowTokens overrides usable input metadata. Zero discovers
	// official-model limits on demand. Custom routes need an override.
	InputContextWindowTokens int64
	Model                    string
	MaxOutputTokens          int
	Options                  Options
	Discovery                model.ToolDiscoveryMode
}

// Model generates complete responses and permits concurrent calls.
type Model struct {
	discovery   model.ToolDiscoveryMode
	inputWindow *conversation.InputWindow
	client      wire.HTTP
	name        string
	maxTokens   int
	strictTools bool
	options     map[string]json.RawMessage
}

// SelectModel validates and snapshots typed model settings without I/O.
func (c *Client) SelectModel(config model.Config) (model.Model, error) {
	cfg, ok := config.(ModelConfig)
	if !ok {
		return nil, fmt.Errorf("inception: invalid model configuration %T", config)
	}
	return c.bind(cfg)
}

func (c *Client) bind(cfg ModelConfig) (*Model, error) {
	maxTokens, err := conversation.ValidateModelConfig(cfg.InputContextWindowTokens, cfg.Model, cfg.MaxOutputTokens)
	if err != nil {
		return nil, fmt.Errorf("inception: %w", err)
	}
	if err := cfg.Discovery.Validate(); err != nil {
		return nil, fmt.Errorf("inception: %w", err)
	}
	if cfg.Discovery == model.ToolDiscoveryProvider || cfg.Discovery == model.ToolDiscoveryHybrid {
		return nil, fmt.Errorf("inception: %s tool discovery is unsupported", cfg.Discovery)
	}
	options, err := cfg.Options.freeze()
	if err != nil {
		return nil, fmt.Errorf("inception: %w", err)
	}
	if err := wire.MergeStringOption(options, cfg.ReasoningEffort, "reasoning_effort"); err != nil {
		return nil, err
	}
	transport := c.transport()
	window := conversation.NewInputWindow(cfg.InputContextWindowTokens, maxTokens, transport.BaseURL, officialBaseURL, transport.Connection.Gateway != nil, cfg.Model, c.ModelInfo)
	return &Model{inputWindow: window, discovery: cfg.Discovery,
		client: transport,
		name:   cfg.Model, maxTokens: maxTokens, options: options,
		strictTools: cfg.Options.StrictTools != nil && *cfg.Options.StrictTools,
	}, nil
}

func (m *Model) input(req model.Request) (map[string]any, error) {
	if err := conversation.ValidateImages(m, req); err != nil {
		return nil, err
	}

	compatible := func(native model.Replay) bool {
		return native.Provider() == providerID && native.Model() == m.name && native.Endpoint() == m.client.BaseURL
	}
	return chatcompletions.Request(req, compatible, providerID, m.name, m.maxTokens, m.strictTools)
}

// ToolHooks reports the selected discovery mode.
func (m *Model) ToolHooks() model.ToolHooks { return model.ToolHooks{Discovery: m.discovery} }

// ModelID returns the configured model identifier without performing I/O.
func (m *Model) ModelID() string { return m.name }

// Generate sends the complete caller-owned context without server-side continuation.
func (m *Model) Generate(ctx context.Context, req model.Request) (model.Response, error) {
	fields, err := m.input(req)
	if err != nil {
		return model.Response{}, err
	}
	body, err := m.client.Post(ctx, "chat/completions", fields, m.options)
	if err != nil {
		return model.Response{}, err
	}
	return m.response(body)
}

// responseAssistant names Mercury's projection in decode errors. It adds no field.
type responseAssistant struct{ chatcompletions.Assistant }

func (m *Model) response(body []byte) (out model.Response, responseErr error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return model.Response{}, fmt.Errorf("inception: decode response: %w", err)
	}
	choice, err := chatcompletions.SingleChoice[responseAssistant](providerID, fields["choices"])
	if err != nil {
		return model.Response{}, err
	}
	message := model.MessageInput{Role: model.Assistant, Replay: model.NewReplay(providerID, m.name, m.client.BaseURL, []model.JSON{choice.Message.Native})}
	defer func() { out.Message = model.NewMessage(message) }()
	out = choice.Response(fields, providerID, m.name)
	summary := wire.DecodeObject(fields["reasoning_summary"])
	if text := wire.String(summary["content"]); text != "" {
		message.Reasoning = []string{text}
	}
	assistant, err := choice.Decoded(providerID)
	if err != nil {
		return out, err
	}
	if err := assistant.ProjectInto(providerID, &message); err != nil {
		return out, err
	}
	out.StopReason, err = chatcompletions.StopReason(providerID, choice.FinishReason, len(message.ToolCalls))
	return out, err
}

// CountInputTokens is unsupported because Mercury has no native counting endpoint.
func (m *Model) CountInputTokens(context.Context, model.Request) (model.TokenCount, error) {
	return model.TokenCount{}, model.ErrTokenCountingUnsupported
}

var _ model.Model = (*Model)(nil)
var _ model.InputTokenCounter = (*Model)(nil)

// InputContextWindow returns usable input tokens, loading metadata when needed.
func (m *Model) InputContextWindow(ctx context.Context) (int64, error) {
	return m.inputWindow.Tokens(ctx)
}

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
func (*Client) ProviderID() string { return providerID }

// ProviderID identifies the typed model configuration's provider.
func (ModelConfig) ProviderID() string { return providerID }

// NewClient snapshots connection settings without retrieving secrets or making requests.
func NewClient(cfg ClientConfig) (*Client, error) {
	cfg.Connection = cfg.Connection.Clone()
	if err := cfg.Connection.Validate(); err != nil {
		return nil, err
	}
	baseURL, err := wire.ClientBaseURL(cfg.Connection, cfg.BaseURL)
	if err != nil {
		return nil, err
	}
	cfg.BaseURL = baseURL
	return &Client{config: cfg}, nil
}

func (c *Client) transport() wire.HTTP {
	baseURL := c.config.BaseURL
	if baseURL == "" {
		baseURL = officialBaseURL
	}
	return wire.HTTP{BaseURL: baseURL, Connection: c.config.Connection, Provider: providerID, Client: c.config.HTTPClient}
}

// ConnectionConfig returns an owned connection snapshot without retrieving credentials.
func (c *Client) ConnectionConfig() provider.ConnectionConfig { return c.config.Connection.Clone() }

// ProviderID identifies the model adapter without reading credentials.
func (m *Model) ProviderID() string { return providerID }

// ImageInputFormats reports image formats supported by this adapter.
func (m *Model) ImageInputFormats() []string { return nil }

// Options configures Mercury chat completions. SelectModel snapshots all values.
type Options struct {
	ReasoningSummary     *bool                      `json:"reasoning_summary,omitempty" yaml:"reasoning_summary,omitempty"`
	ReasoningSummaryWait *bool                      `json:"reasoning_summary_wait,omitempty" yaml:"reasoning_summary_wait,omitempty"`
	Temperature          *float64                   `json:"temperature,omitempty" yaml:"temperature,omitempty"`
	StopSequences        []string                   `json:"stop,omitempty" yaml:"stop,omitempty"`
	ToolChoice           *ToolChoice                `json:"tool_choice,omitempty" yaml:"tool_choice,omitempty"`
	ResponseFormat       *TextFormat                `json:"response_format,omitempty" yaml:"response_format,omitempty"`
	StrictTools          *bool                      `json:"-" yaml:"strict_tools,omitempty"`
	ExtraBody            map[string]json.RawMessage `json:"-" yaml:"-"`
}

// ToolChoice selects auto, none, required, or a named function.
type ToolChoice struct {
	Type string `yaml:"type"`
	Name string `yaml:"name"`
}

// MarshalJSON encodes Mercury's string or named-function choice.
func (c ToolChoice) MarshalJSON() ([]byte, error) {
	return chatcompletions.MarshalToolChoice(c.Type, c.Name)
}

// TextFormat selects text, json_object, or json_schema output.
type TextFormat struct {
	Type       string      `json:"type" yaml:"type,omitempty"`
	JSONSchema *JSONSchema `json:"json_schema,omitempty" yaml:"json_schema,omitempty"`
}

// JSONSchema specifies the schema for structured output.
type JSONSchema struct {
	Name        string         `json:"name" yaml:"name,omitempty"`
	Description string         `json:"description,omitempty" yaml:"description,omitempty"`
	Schema      map[string]any `json:"schema,omitempty" yaml:"schema,omitempty"`
	Strict      *bool          `json:"strict,omitempty" yaml:"strict,omitempty"`
}

func (o Options) freeze() (map[string]json.RawMessage, error) {
	if o.Temperature != nil && (*o.Temperature < 0.5 || *o.Temperature > 1) {
		return nil, fmt.Errorf("temperature must be between 0.5 and 1")
	}
	return chatcompletions.FreezeOptions(o, o.ExtraBody)
}

// ResetContext explicitly starts a new prefix using visible text and tool exchanges.
// Native reasoning/replay is discarded only in this returned copy.
func (m *Model) ResetContext(ctx context.Context, messages []model.Message) ([]model.Message, error) {
	return conversation.ResetHistory(ctx, messages)
}
