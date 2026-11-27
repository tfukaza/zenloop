---
layout: ../../../../../layouts/Docs.astro
title: "sdk/provider/openrouter API"
---

# sdk/provider/openrouter API


Import `github.com/tfukaza/zenloop/sdk/provider/openrouter`. This reference includes all exported declarations and their source comments.

[Source](https://github.com/tfukaza/zenloop/tree/main/sdk/provider/openrouter)

```go
package openrouter // import "github.com/tfukaza/zenloop/sdk/provider/openrouter"

Package openrouter adapts OpenRouter Chat Completions API over HTTP.

TYPES

type Client struct {
	// Has unexported fields.
}
    Client owns immutable connection settings. It supports concurrent use.

func NewClient(cfg ClientConfig) (*Client, error)
    NewClient snapshots connection settings without retrieving secrets or making
    requests.

func (c *Client) ConnectionConfig() provider.ConnectionConfig
    ConnectionConfig returns an owned connection snapshot without retrieving
    credentials.

func (*Client) ProviderID() string
    ProviderID identifies the native protocol.

func (c *Client) SelectModel(config model.Config) (model.Model, error)
    SelectModel validates and snapshots typed model settings without I/O.

type ClientConfig struct {
	BaseURL    string
	HTTPClient *http.Client
	Connection provider.ConnectionConfig
}
    ClientConfig configures reusable transport and authentication, separate from
    models.

type JSONSchema struct {
	Name        string         `json:"name" yaml:"name,omitempty"`
	Description string         `json:"description,omitempty" yaml:"description,omitempty"`
	Schema      map[string]any `json:"schema,omitempty" yaml:"schema,omitempty"`
	Strict      *bool          `json:"strict,omitempty" yaml:"strict,omitempty"`
}
    JSONSchema specifies the schema for structured output.

type Model struct {
	// Has unexported fields.
}
    Model generates complete responses and permits concurrent calls.

func (m *Model) ConnectionConfig() provider.ConnectionConfig
    ConnectionConfig returns an owned snapshot of this model's connection
    policy.

func (m *Model) CountInputTokens(context.Context, model.Request) (model.TokenCount, error)
    CountInputTokens reports that native input counting is unsupported.

func (m *Model) Generate(ctx context.Context, req model.Request) (model.Response, error)
    Generate sends the complete caller-owned context without server-side
    continuation.

func (m *Model) ImageInputFormats() []string
    ImageInputFormats reports image formats supported by this adapter.

func (m *Model) InputContextWindow() int64
    InputContextWindow returns usable input tokens without I/O, or zero if
    unknown. This metadata does not enable SDK compaction.

func (m *Model) ModelID() string
    ModelID returns the configured model identifier without performing I/O.

func (m *Model) ProviderID() string
    ProviderID identifies the model adapter without reading credentials.

func (m *Model) ResetContext(ctx context.Context, messages []model.Message) ([]model.Message, error)
    ResetContext explicitly starts a new prefix using visible text and tool
    exchanges. Native reasoning/replay is discarded only in this returned copy.

type ModelConfig struct {
	// ReasoningEffort selects native reasoning effort. Empty uses the provider default.
	ReasoningEffort string
	// InputContextWindowTokens overrides usable input metadata. Zero reports
	// unknown; OpenRouter model limits require an explicit override.
	InputContextWindowTokens int64
	Model                    string
	MaxOutputTokens          int
	Options                  Options
}
    ModelConfig selects typed generation settings, separate from connection
    credentials.

func (ModelConfig) ProviderID() string
    ProviderID identifies the typed model configuration's provider.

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
    Options configures OpenRouter chat completions. SelectModel snapshots all
    values.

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
    ProviderOptions supplies request-level upstream routing preferences. Omitted
    fields use OpenRouter defaults.

type ReasoningOptions struct {
	MaxTokens *int  `json:"max_tokens,omitempty" yaml:"max_tokens,omitempty"`
	Enabled   *bool `json:"enabled,omitempty" yaml:"enabled,omitempty"`
}
    ReasoningOptions controls OpenRouter reasoning budgets and enablement.

type TextFormat struct {
	Type       string      `json:"type" yaml:"type,omitempty"`
	JSONSchema *JSONSchema `json:"json_schema,omitempty" yaml:"json_schema,omitempty"`
}
    TextFormat selects text, json_object, or json_schema output.

type ToolChoice struct {
	Type string `yaml:"type"`
	Name string `yaml:"name"`
}
    ToolChoice selects auto, none, required, or a named function.

func (c ToolChoice) MarshalJSON() ([]byte, error)
    MarshalJSON encodes OpenRouter's string or named-function choice.
```
