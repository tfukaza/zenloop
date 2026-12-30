// Package openrouter adapts OpenRouter Chat Completions API over HTTP.
package openrouter

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/internal/chatcompletions"
	"github.com/tfukaza/zenloop/sdk/provider/internal/conversation"
	"github.com/tfukaza/zenloop/sdk/provider/internal/wire"
)

const (
	providerID      = "openrouter"
	officialBaseURL = "https://openrouter.ai/api/v1"
)

// ErrIncompatibleReplay means the request carries native replay from another
// provider, model, or endpoint. Reset the context explicitly before retrying.
var ErrIncompatibleReplay = errors.New("openrouter: incompatible native replay requires explicit context reset")

// ModelConfig selects typed generation settings, separate from connection credentials.
type ModelConfig struct {
	// ReasoningEffort selects native reasoning effort. Empty uses the provider default.
	ReasoningEffort string
	// InputContextWindowTokens overrides usable input metadata. Zero discovers
	// the advertised top-provider limits. Custom routes need an override.
	InputContextWindowTokens int64
	Model                    string
	MaxOutputTokens          int
	Options                  Options
}

// Model generates complete responses and permits concurrent calls.
type Model struct {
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
		return nil, fmt.Errorf("openrouter: invalid model configuration %T", config)
	}
	return c.bind(cfg)
}

func (c *Client) bind(cfg ModelConfig) (*Model, error) {
	maxTokens, err := conversation.ValidateModelConfig(cfg.InputContextWindowTokens, cfg.Model, cfg.MaxOutputTokens)
	if err != nil {
		return nil, fmt.Errorf("openrouter: %w", err)
	}
	options, err := cfg.Options.freeze()
	if err != nil {
		return nil, fmt.Errorf("openrouter: %w", err)
	}
	if err := wire.MergeStringOption(options, cfg.ReasoningEffort, "reasoning", "effort"); err != nil {
		return nil, err
	}
	reasoning := wire.DecodeObject(options["reasoning"])
	if wire.String(reasoning["effort"]) != "" && len(reasoning["max_tokens"]) != 0 {
		return nil, fmt.Errorf("openrouter: reasoning effort and token budget are mutually exclusive")
	}
	if raw, ok := reasoning["max_tokens"]; ok {
		budget := wire.Counter(raw)
		if budget == nil || *budget <= 0 {
			return nil, fmt.Errorf("openrouter: reasoning max_tokens must be positive")
		}
	}
	transport := c.transport()
	window := conversation.NewInputWindow(cfg.InputContextWindowTokens, maxTokens, transport.BaseURL, officialBaseURL, transport.Connection.Gateway != nil, cfg.Model, c.ModelInfo)
	return &Model{inputWindow: window,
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
	for _, msg := range req.Messages().All() {
		if native := msg.Replay(); native.Blocks().Len() > 0 && !compatible(native) {
			return nil, ErrIncompatibleReplay
		}
	}
	return chatcompletions.Request(req, compatible, providerID, m.name, m.maxTokens, m.strictTools)
}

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

type responseAssistant struct {
	chatcompletions.Assistant
	Images       json.RawMessage `json:"images"`
	Audio        json.RawMessage `json:"audio"`
	FunctionCall json.RawMessage `json:"function_call"`
	Refusal      string          `json:"refusal"`
}

func (m *Model) response(body []byte) (out model.Response, responseErr error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return model.Response{}, fmt.Errorf("openrouter: decode response: %w", err)
	}
	if err := embeddedError(fields["error"]); err != nil {
		return out, err
	}
	choice, err := chatcompletions.SingleChoice[responseAssistant](providerID, fields["choices"])
	if err != nil {
		return model.Response{}, err
	}
	if err := embeddedError(choice.Error); err != nil {
		return out, err
	}
	message := model.MessageInput{Role: model.Assistant, Replay: model.NewReplay(providerID, m.name, m.client.BaseURL, []model.JSON{choice.Message.Native})}
	defer func() { out.Message = model.NewMessage(message) }()
	out = choice.Response(fields, providerID, m.name)
	assistantReasoning := wire.DecodeObject([]byte(choice.Message.Native.String()))
	if text := wire.String(assistantReasoning["reasoning"]); text != "" {
		message.Reasoning = []string{text}
	} else {
		var details []map[string]json.RawMessage
		_ = json.Unmarshal(assistantReasoning["reasoning_details"], &details)
		for _, detail := range details {
			if text := wire.String(detail["text"]); text != "" {
				message.Reasoning = append(message.Reasoning, text)
			} else if text := wire.String(detail["summary"]); text != "" {
				message.Reasoning = append(message.Reasoning, text)
			}
		}
	}
	assistant, err := choice.Decoded(providerID)
	if err != nil {
		return out, err
	}
	for _, generated := range []json.RawMessage{assistant.Images, assistant.Audio, assistant.FunctionCall} {
		if len(generated) > 0 && !bytes.Equal(generated, []byte("null")) && !bytes.Equal(generated, []byte("[]")) {
			return out, fmt.Errorf("openrouter: unsupported generated output")
		}
	}
	if err := assistant.ProjectInto(providerID, &message); err != nil {
		return out, err
	}
	out.StopReason, err = chatcompletions.StopReason(providerID, choice.FinishReason, len(message.ToolCalls))
	if err != nil {
		return out, err
	}
	if assistant.Refusal != "" {
		out.StopReason = model.Refusal
	}
	return out, nil
}

// CountInputTokens reports that native input counting is unsupported.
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

func embeddedError(raw json.RawMessage) error {
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil
	}
	fields := wire.DecodeObject(raw)
	code := wire.String(fields["code"])
	if code == "" {
		code = string(fields["code"])
	}
	return &provider.APIError{Provider: providerID, Code: code, Message: wire.String(fields["message"])}
}

// ImageInputFormats reports image formats supported by this adapter.
func (m *Model) ImageInputFormats() []string { return model.ImageFormats() }

// Options configures OpenRouter chat completions. SelectModel snapshots all values.
type Options struct {
	Reasoning         *ReasoningOptions          `json:"reasoning,omitempty" yaml:"reasoning,omitempty"`
	Provider          *ProviderOptions           `json:"provider,omitempty" yaml:"provider,omitempty"`
	TopP              *float64                   `json:"top_p,omitempty" yaml:"top_p,omitempty"`
	ParallelToolCalls *bool                      `json:"parallel_tool_calls,omitempty" yaml:"parallel_tool_calls,omitempty"`
	Temperature       *float64                   `json:"temperature,omitempty" yaml:"temperature,omitempty"`
	StopSequences     []string                   `json:"stop,omitempty" yaml:"stop,omitempty"`
	ToolChoice        *ToolChoice                `json:"tool_choice,omitempty" yaml:"tool_choice,omitempty"`
	ResponseFormat    *TextFormat                `json:"response_format,omitempty" yaml:"response_format,omitempty"`
	StrictTools       *bool                      `json:"-" yaml:"strict_tools,omitempty"`
	ExtraBody         map[string]json.RawMessage `json:"-" yaml:"-"`
}

// ToolChoice selects auto, none, required, or a named function.
type ToolChoice struct {
	Type string `yaml:"type"`
	Name string `yaml:"name"`
}

// MarshalJSON encodes OpenRouter's string or named-function choice.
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
	if o.Temperature != nil && (*o.Temperature < 0 || *o.Temperature > 2) {
		return nil, fmt.Errorf("temperature must be between 0 and 2")
	}
	if o.TopP != nil && (*o.TopP < 0 || *o.TopP > 1) {
		return nil, fmt.Errorf("top_p must be between 0 and 1")
	}
	if p := o.Provider; p != nil {
		switch p.Sort {
		case "", "price", "latency", "throughput":
		default:
			return nil, fmt.Errorf("unsupported provider sort %q", p.Sort)
		}
		switch p.DataCollection {
		case "", "allow", "deny":
		default:
			return nil, fmt.Errorf("unsupported data collection policy %q", p.DataCollection)
		}
	}
	if r := o.Reasoning; r != nil && r.MaxTokens != nil && *r.MaxTokens <= 0 {
		return nil, fmt.Errorf("reasoning max_tokens must be positive")
	}
	return chatcompletions.FreezeOptions(o, o.ExtraBody)
}

// ProviderOptions supplies request-level upstream routing preferences. Omitted fields use OpenRouter defaults.
type ProviderOptions struct {
	Order             []string `json:"order,omitempty" yaml:"order,omitempty"`
	Only              []string `json:"only,omitempty" yaml:"only,omitempty"`
	Ignore            []string `json:"ignore,omitempty" yaml:"ignore,omitempty"`
	AllowFallbacks    *bool    `json:"allow_fallbacks,omitempty" yaml:"allow_fallbacks,omitempty"`
	RequireParameters *bool    `json:"require_parameters,omitempty" yaml:"require_parameters,omitempty"`
	DataCollection    string   `json:"data_collection,omitempty" yaml:"data_collection,omitempty"`
	ZDR               *bool    `json:"zdr,omitempty" yaml:"zdr,omitempty"`
	Sort              string   `json:"sort,omitempty" yaml:"sort,omitempty"`
}

// ReasoningOptions controls OpenRouter reasoning budgets and enablement.
type ReasoningOptions struct {
	MaxTokens *int  `json:"max_tokens,omitempty" yaml:"max_tokens,omitempty"`
	Enabled   *bool `json:"enabled,omitempty" yaml:"enabled,omitempty"`
}

// ResetContext explicitly starts a new prefix using visible text and tool exchanges.
// Native reasoning/replay is discarded only in this returned copy.
func (m *Model) ResetContext(ctx context.Context, messages []model.Message) ([]model.Message, error) {
	return conversation.ResetHistory(ctx, messages)
}
