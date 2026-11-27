// Package inception adapts Inception's Mercury Chat Completions API over HTTP.
package inception

import (
	"bytes"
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
	// ReasoningEffort selects native reasoning effort. Empty uses the provider default.
	ReasoningEffort string
	// InputContextWindowTokens overrides usable input metadata. Zero uses known
	// official-model limits; custom endpoints and unknown models need an override.
	InputContextWindowTokens int64
	Model                    string
	MaxOutputTokens          int
	Options                  Options
}

// Model generates complete responses and permits concurrent calls.
type Model struct {
	inputContextWindowTokens int64
	client                   providerutil.HTTP
	name                     string
	maxTokens                int
	strictTools              bool
	options                  map[string]json.RawMessage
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
	connection := c.config.Connection
	baseURL := c.config.BaseURL
	httpClient := c.config.HTTPClient
	if cfg.InputContextWindowTokens < 0 {
		return nil, fmt.Errorf("inception: input context window must be nonnegative")
	}
	maxTokens, err := providerutil.Validate(cfg.Model, baseURL, cfg.MaxOutputTokens)
	if err != nil {
		return nil, fmt.Errorf("inception: %w", err)
	}
	options, err := cfg.Options.freeze()
	if err != nil {
		return nil, fmt.Errorf("inception: %w", err)
	}
	if err := providerutil.MergeStringOption(options, cfg.ReasoningEffort, "reasoning_effort"); err != nil {
		return nil, err
	}
	if baseURL == "" {
		baseURL = "https://api.inceptionlabs.ai/v1"
	}
	return &Model{inputContextWindowTokens: providerutil.ModelInputWindow("inception", cfg.Model, baseURL, "https://api.inceptionlabs.ai/v1", cfg.InputContextWindowTokens, maxTokens),
		client: providerutil.HTTP{Provider: "inception", Connection: connection, BaseURL: baseURL, Client: httpClient},
		name:   cfg.Model, maxTokens: maxTokens, options: options,
		strictTools: cfg.Options.StrictTools != nil && *cfg.Options.StrictTools,
	}, nil
}

type functionDefinition struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Parameters  any    `json:"parameters,omitzero"`
	Strict      bool   `json:"strict"`
}

type functionTool struct {
	Type     string             `json:"type"`
	Function functionDefinition `json:"function"`
}

func (m *Model) input(req model.Request) (map[string]any, error) {
	if err := providerutil.ValidateImages(m, req); err != nil {
		return nil, err
	}

	compatible := func(native model.Replay) bool {
		return native.Provider() == "inception" && native.Model() == m.name && native.Endpoint() == m.client.BaseURL
	}
	history, err := providerutil.PortableHistory(req.Messages(), compatible)
	if err != nil {
		return nil, fmt.Errorf("inception: %w", err)
	}

	messages := make([]any, 0, req.Messages().Len()+1)
	if !req.PreparedSystemPrompt().Empty() {
		messages = append(messages, map[string]any{"role": "system", "content": req.PreparedSystemPrompt()})
	}
	for _, msg := range history {
		switch msg.Role() {
		case model.User:
			messages = append(messages, map[string]any{"role": "user", "content": msg.PreparedText()})
		case model.Assistant:
			if native := msg.Replay(); compatible(native) {
				if native.Blocks().Len() != 1 {
					return nil, fmt.Errorf("inception: retained replay requires one assistant message")
				}
				messages = append(messages, native.Blocks().At(0))
			} else {
				assistant := map[string]any{"role": "assistant", "content": msg.PreparedText()}
				if msg.ToolCalls().Len() > 0 {
					calls := make([]any, 0, msg.ToolCalls().Len())
					for _, call := range msg.ToolCalls().All() {
						calls = append(calls, map[string]any{"id": providerutil.CallID(call), "type": "function", "function": map[string]string{"name": call.Name(), "arguments": call.Arguments().String()}})
					}
					assistant["tool_calls"] = calls
				}
				if !msg.PreparedText().Empty() || msg.ToolCalls().Len() > 0 {
					messages = append(messages, assistant)
				}
			}
		case model.Tool:
			for _, result := range msg.ToolResults().All() {
				text := result.PreparedEnvelope()
				messages = append(messages, map[string]any{"role": "tool", "content": text, "tool_call_id": providerutil.ResultID(result)})
			}
		default:
			return nil, fmt.Errorf("inception: unsupported history role %q", msg.Role())
		}
	}
	fields := map[string]any{"model": m.name, "messages": messages, "max_completion_tokens": m.maxTokens, "stream": false}
	if req.Tools().Len() > 0 {
		tools := make([]functionTool, req.Tools().Len())
		for i, definition := range req.Tools().All() {
			tools[i] = functionTool{Type: "function", Function: functionDefinition{
				Name: definition.Name(), Description: definition.Description(), Parameters: providerutil.ToolParameters(definition.Parameters(), m.strictTools), Strict: m.strictTools,
			}}
		}
		fields["tools"] = tools
	}
	return fields, nil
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
	Role      string          `json:"role"`
	Content   json.RawMessage `json:"content"`
	ToolCalls []struct {
		ID       string `json:"id"`
		Type     string `json:"type"`
		Function struct {
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"function"`
	} `json:"tool_calls"`
}

func (m *Model) response(body []byte) (out model.Response, responseErr error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return model.Response{}, fmt.Errorf("inception: decode response: %w", err)
	}
	var choices []struct {
		Index        *int                                          `json:"index"`
		Message      providerutil.ResponseBlock[responseAssistant] `json:"message"`
		FinishReason string                                        `json:"finish_reason"`
	}
	if err := json.Unmarshal(fields["choices"], &choices); err != nil {
		return model.Response{}, fmt.Errorf("inception: decode choices: %w", err)
	}
	if len(choices) != 1 || choices[0].Index == nil || *choices[0].Index != 0 {
		return model.Response{}, fmt.Errorf("inception: expected exactly one choice at index zero")
	}
	choice := choices[0]
	message := model.MessageInput{Role: model.Assistant, Replay: model.NewReplay("inception", m.name, m.client.BaseURL, []model.JSON{choice.Message.Native})}
	defer func() { out.Message = model.NewMessage(message) }()
	out = model.Response{Metadata: providerutil.MetadataFields(fields)}
	out.Metadata.StopReason = choice.FinishReason
	m.usage(fields["usage"], &out)
	summary := providerutil.DecodeObject(fields["reasoning_summary"])
	if text := providerutil.String(summary["content"]); text != "" {
		message.Reasoning = []string{text}
	}
	assistant := choice.Message.Projection
	if err := choice.Message.Err; err != nil {
		return out, fmt.Errorf("inception: decode assistant message: %w", err)
	}
	if assistant.Role != "assistant" {
		return out, fmt.Errorf("inception: unexpected generated role %q", assistant.Role)
	}
	if len(assistant.Content) > 0 && !bytes.Equal(assistant.Content, []byte("null")) {
		if err := json.Unmarshal(assistant.Content, &message.Text); err != nil {
			return out, fmt.Errorf("inception: non-text output is unsupported")
		}
	}
	for _, call := range assistant.ToolCalls {
		if call.Type != "function" {
			return out, fmt.Errorf("inception: unsupported tool call %q", call.Type)
		}
		message.ToolCalls = append(message.ToolCalls, model.NewToolCall(model.ToolCallInput{ID: call.ID, Name: call.Function.Name, Arguments: json.RawMessage(call.Function.Arguments)}))
	}
	switch choice.FinishReason {
	case "stop":
		out.StopReason = model.Complete
		if len(message.ToolCalls) > 0 {
			out.StopReason = model.ToolCalls
		}
	case "tool_calls":
		if len(message.ToolCalls) == 0 {
			return out, fmt.Errorf("inception: tool_calls finish reason without calls")
		}
		out.StopReason = model.ToolCalls
	case "length":
		out.StopReason = model.OutputLimit
	case "content_filter":
		out.StopReason = model.Blocked
	default:
		return out, fmt.Errorf("inception: unexpected finish reason %q", choice.FinishReason)
	}
	return out, nil
}

func (m *Model) usage(raw json.RawMessage, out *model.Response) {
	u := providerutil.DecodeObject(raw)
	if count := providerutil.Counter(u["prompt_tokens"]); count != nil {
		out.Usage.InputTokens = *count
		if *count >= 0 {
			out.InputTokenCount = &model.TokenCount{Known: true, Tokens: *count, Provider: "inception", Model: m.name, Source: "reported_usage", Accuracy: "reported"}
		}
	}
	if count := providerutil.Counter(u["completion_tokens"]); count != nil {
		out.Usage.OutputTokens = *count
	}
	if count := providerutil.Counter(u["total_tokens"]); count != nil {
		out.Usage.TotalTokens = *count
	} else {
		out.Usage.TotalTokens = out.Usage.InputTokens + out.Usage.OutputTokens
	}
	cached := providerutil.DecodeObject(u["prompt_tokens_details"])
	reasoning := providerutil.DecodeObject(u["completion_tokens_details"])
	out.Usage.CachedInputTokens = usageDetail(cached, "cached_tokens", u["cached_input_tokens"])
	out.Usage.ReasoningTokens = usageDetail(reasoning, "reasoning_tokens", u["reasoning_tokens"])
}

func usageDetail(details map[string]json.RawMessage, key string, fallback json.RawMessage) *int64 {
	if raw, present := details[key]; present {
		return providerutil.Counter(raw)
	}
	return providerutil.Counter(fallback)
}

// CountInputTokens is unsupported because Mercury has no native counting endpoint.
func (m *Model) CountInputTokens(context.Context, model.Request) (model.TokenCount, error) {
	return model.TokenCount{}, model.ErrTokenCountingUnsupported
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
func (*Client) ProviderID() string { return "inception" }

// ProviderID identifies the typed model configuration's provider.
func (ModelConfig) ProviderID() string { return "inception" }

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
			return nil, fmt.Errorf("gateway URL is missing for inception")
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
func (m *Model) ProviderID() string { return "inception" }

// ImageInputFormats reports image formats supported by this adapter.
func (m *Model) ImageInputFormats() []string { return nil }
