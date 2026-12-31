// Package openrouter adapts the OpenRouter Responses API over HTTP.
package openrouter

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/internal/conversation"
	"github.com/tfukaza/zenloop/sdk/provider/internal/responses"
	"github.com/tfukaza/zenloop/sdk/provider/internal/wire"
)

const (
	providerID      = "openrouter"
	officialBaseURL = "https://openrouter.ai/api/v1"
	responsePath    = "responses"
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
		return nil, fmt.Errorf("openrouter: invalid model configuration %T", config)
	}
	return c.bind(cfg)
}

func (c *Client) bind(cfg ModelConfig) (*Model, error) {
	maxTokens, err := conversation.ValidateModelConfig(cfg.InputContextWindowTokens, cfg.Model, cfg.MaxOutputTokens)
	if err != nil {
		return nil, fmt.Errorf("openrouter: %w", err)
	}
	if err := cfg.Discovery.Validate(); err != nil {
		return nil, fmt.Errorf("openrouter: %w", err)
	}
	if cfg.Discovery == model.ToolDiscoveryProvider {
		return nil, fmt.Errorf("openrouter: provider tool discovery is unsupported")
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
	return &Model{inputWindow: window, discovery: cfg.Discovery,
		client: transport,
		name:   cfg.Model, maxTokens: maxTokens, options: options,
		strictTools: cfg.Options.StrictTools != nil && *cfg.Options.StrictTools,
	}, nil
}

func (m *Model) hybridSearch() bool { return m.discovery == model.ToolDiscoveryHybrid }

// ToolLoadingCapabilities reports the selected Responses tool protocol.
func (m *Model) ToolLoadingCapabilities() model.ToolLoadingCapabilities {
	return model.ToolLoadingCapabilities{HybridSearch: m.hybridSearch()}
}

// ToolHooks binds the selected discovery protocol for replay.
func (m *Model) ToolHooks() model.ToolHooks {
	hooks := model.ToolHooks{
		Discovery: m.discovery,
		ValidateToolSession: func() (model.ToolSessionBinding, error) {
			return model.ToolSessionBinding{Key: "openrouter client tool search", Value: fmt.Sprint(m.hybridSearch())}, nil
		},
	}
	if m.hybridSearch() {
		hooks.ProjectToolRequest = conversation.HybridTools
	}
	return hooks
}

func (m *Model) replayEndpoint() string {
	return m.client.Endpoint(responsePath)
}

func (m *Model) input(req model.Request) (map[string]any, error) {
	if err := conversation.ValidateImages(m, req); err != nil {
		return nil, err
	}
	compatible := func(native model.Replay) bool {
		return native.Provider() == providerID && native.Model() == m.name && native.Endpoint() == m.replayEndpoint()
	}
	for _, msg := range req.Messages().All() {
		if native := msg.Replay(); native.Blocks().Len() > 0 && !compatible(native) {
			return nil, ErrIncompatibleReplay
		}
	}
	history, err := conversation.PortableHistory(req.Messages(), compatible)
	if err != nil {
		return nil, fmt.Errorf("openrouter: %w", err)
	}
	input := make([]any, 0, len(history))
	var catalog map[string]model.ToolDefinition
	var baseline map[string]bool
	if m.hybridSearch() {
		catalog = conversation.ToolCatalog(req)
		baseline = conversation.BaselineSearchMatches(req, catalog)
	}
	for _, msg := range history {
		switch msg.Role() {
		case model.User, model.Developer:
			content := any(msg.PreparedText())
			if conversation.HasImages(msg.Content()) {
				content = responses.Content.Parts(msg.Content())
			}
			input = append(input, map[string]any{"role": msg.Role(), "content": content})
		case model.Assistant:
			if native := msg.Replay(); compatible(native) {
				for _, item := range native.Blocks().All() {
					input = append(input, item)
				}
				continue
			}
			if !msg.PreparedText().Empty() {
				input = append(input, map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": msg.PreparedText()}}})
			}
			for _, call := range msg.ToolCalls().All() {
				input = append(input, map[string]any{"type": "function_call", "call_id": conversation.CallID(call), "name": call.Name(), "arguments": call.Arguments().String()})
			}
		case model.Tool:
			for _, result := range msg.ToolResults().All() {
				var loaded []responses.FunctionTool
				if m.hybridSearch() && result.Name() == model.ToolSearchName && !result.HasError() {
					matches := conversation.SearchMatches(result, catalog)
					if len(matches) != result.SchemaTools().Len() {
						names := make([]string, 0, len(matches))
						for _, definition := range matches {
							names = append(names, definition.Name())
						}
						in := result.Input()
						in.Data, _ = json.Marshal(map[string]any{"tools": names})
						result = model.NewToolResult(in)
					}
					for _, definition := range matches {
						loaded = append(loaded, m.function(definition))
					}
				}
				output := any(result.PreparedEnvelope())
				if conversation.HasImages(result.Content()) {
					output = responses.Content.ToolResultParts(result)
				}
				callID := conversation.ResultID(result)
				input = append(input, map[string]any{"type": "function_call_output", "call_id": callID, "output": output})
				if len(loaded) > 0 {
					input = append(input, responses.SearchOutput(callID, loaded, false))
				}
			}
		default:
			return nil, fmt.Errorf("openrouter: unsupported history role %q", msg.Role())
		}
	}
	fields := map[string]any{"model": m.name, "instructions": req.PreparedSystemPrompt(), "input": input,
		"max_output_tokens": m.maxTokens, "store": false, "include": []string{"reasoning.encrypted_content"}}
	active := req.ActiveTools()
	if active.Len() > 0 {
		tools := make([]responses.FunctionTool, 0, active.Len())
		for _, d := range active.All() {
			entry := m.function(d)
			entry.Deferred = m.hybridSearch() && d.Deferred() && !baseline[d.Name()]
			tools = append(tools, entry)
		}
		fields["tools"] = tools
	}
	return fields, nil
}

func (m *Model) function(d model.ToolDefinition) responses.FunctionTool {
	return responses.FunctionTool{Type: "function", Name: d.Name(), Description: d.Description(),
		Parameters: conversation.ToolParameters(d.Parameters(), m.strictTools), Strict: m.strictTools}
}

// ModelID returns the configured model identifier without performing I/O.
func (m *Model) ModelID() string { return m.name }

// Generate sends the complete caller-owned context without server-side continuation.
func (m *Model) Generate(ctx context.Context, req model.Request) (model.Response, error) {
	fields, err := m.input(req)
	if err != nil {
		return model.Response{}, err
	}
	body, err := m.client.Post(ctx, responsePath, fields, m.options)
	if err != nil {
		return model.Response{}, err
	}
	return m.response(body)
}

func (m *Model) response(body []byte) (out model.Response, responseErr error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return out, fmt.Errorf("openrouter: decode response: %w", err)
	}
	if err := embeddedError(fields["error"]); err != nil {
		return out, err
	}
	out.Metadata = wire.Metadata(fields)
	out.Metadata.StopReason = wire.String(fields["status"])
	responses.SetUsage(&out, fields, providerID, m.name)

	var native []wire.ResponseBlock[responses.Item]
	if err := json.Unmarshal(fields["output"], &native); err != nil {
		return out, fmt.Errorf("openrouter: decode output: %w", err)
	}
	blocks := make([]model.JSON, len(native))
	for i, raw := range native {
		blocks[i] = raw.Native
	}
	message := model.MessageInput{Role: model.Assistant, Replay: model.NewReplay(providerID, m.name, m.replayEndpoint(), blocks)}
	var visible strings.Builder
	defer func() {
		message.Text = visible.String()
		out.Message = model.NewMessage(message)
	}()
	refused, partial := false, false
	for _, raw := range native {
		if raw.Err != nil {
			return out, fmt.Errorf("openrouter: decode output item: %w", raw.Err)
		}
		item := raw.Projection
		partial = partial || item.Status != "" && item.Status != "completed"
		switch item.Type {
		case "message":
			if item.Role != "assistant" {
				return out, fmt.Errorf("openrouter: unexpected generated role %q", item.Role)
			}
			for _, content := range item.Content {
				switch content.Type {
				case "output_text":
					visible.WriteString(content.Text)
				case "refusal":
					refused = true
					visible.WriteString(content.Refusal)
				default:
					return out, fmt.Errorf("openrouter: unsupported message content %q", content.Type)
				}
			}
		case "function_call":
			if item.CallID == "" || item.Name == "" || item.Async || item.Namespace != "" {
				return out, fmt.Errorf("openrouter: unsupported function call")
			}
			var arguments string
			if err := json.Unmarshal(item.Arguments, &arguments); err != nil {
				return out, fmt.Errorf("openrouter: decode function arguments: %w", err)
			}
			message.ToolCalls = append(message.ToolCalls, model.NewToolCall(model.ToolCallInput{ID: item.CallID, Name: item.Name, Arguments: json.RawMessage(arguments)}))
		case "reasoning":
			for _, summary := range item.Summary {
				message.Reasoning = append(message.Reasoning, summary.Text)
			}
		default:
			return out, fmt.Errorf("openrouter: unsupported output item %q", item.Type)
		}
	}
	out.StopReason, responseErr = responses.StopReason(fields, providerID, partial, refused, len(message.ToolCalls) > 0)
	return out, responseErr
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

// Options configures OpenRouter Responses. SelectModel snapshots all values.
type Options struct {
	Reasoning         *ReasoningOptions          `json:"reasoning,omitempty" yaml:"reasoning,omitempty"`
	Provider          *ProviderOptions           `json:"provider,omitempty" yaml:"provider,omitempty"`
	TopP              *float64                   `json:"top_p,omitempty" yaml:"top_p,omitempty"`
	ParallelToolCalls *bool                      `json:"parallel_tool_calls,omitempty" yaml:"parallel_tool_calls,omitempty"`
	Temperature       *float64                   `json:"temperature,omitempty" yaml:"temperature,omitempty"`
	StopSequences     []string                   `json:"stop,omitempty" yaml:"stop,omitempty"`
	ToolChoice        *ToolChoice                `json:"tool_choice,omitempty" yaml:"tool_choice,omitempty"`
	Text              *TextOptions               `json:"text,omitempty" yaml:"text,omitempty"`
	StrictTools       *bool                      `json:"-" yaml:"strict_tools,omitempty"`
	ExtraBody         map[string]json.RawMessage `json:"-" yaml:"-"`
}

// ToolChoice selects auto, none, required, or a named function.
type ToolChoice = responses.ToolChoice

// TextOptions configures text and structured output.
type TextOptions struct {
	Format    *TextFormat `json:"format,omitempty" yaml:"format,omitempty"`
	Verbosity string      `json:"verbosity,omitempty" yaml:"verbosity,omitempty"`
}

// TextFormat selects text, json_object, or json_schema output.
type TextFormat struct {
	Type        string         `json:"type" yaml:"type"`
	Name        string         `json:"name,omitempty" yaml:"name,omitempty"`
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
	return wire.Options(o, o.ExtraBody, "model", "input", "instructions", "tools", "max_output_tokens", "store", "stream", "background", "previous_response_id", "conversation", "include", "prompt", "messages", "response_format", "max_tokens", "max_completion_tokens")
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
	Summary   string `json:"summary,omitempty" yaml:"summary,omitempty"`
	MaxTokens *int   `json:"max_tokens,omitempty" yaml:"max_tokens,omitempty"`
	Enabled   *bool  `json:"enabled,omitempty" yaml:"enabled,omitempty"`
}

// ResetContext explicitly starts a new prefix using visible text and tool exchanges.
// Native reasoning/replay is discarded only in this returned copy.
func (m *Model) ResetContext(ctx context.Context, messages []model.Message) ([]model.Message, error) {
	return conversation.ResetHistory(ctx, messages)
}
