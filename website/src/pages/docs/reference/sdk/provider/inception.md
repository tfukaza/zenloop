---
layout: ../../../../../layouts/Docs.astro
title: "sdk/provider/inception API"
---

# sdk/provider/inception API


Import `github.com/tfukaza/zenloop/sdk/provider/inception`. This reference includes all exported declarations and their source comments.

[Source](https://github.com/tfukaza/zenloop/tree/main/sdk/provider/inception)

```go
package inception // import "github.com/tfukaza/zenloop/sdk/provider/inception"

Package inception adapts Inception's Mercury Chat Completions API over HTTP.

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
    CountInputTokens is unsupported because Mercury has no native counting
    endpoint.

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
	// InputContextWindowTokens overrides usable input metadata. Zero uses known
	// official-model limits; custom endpoints and unknown models need an override.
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
	ReasoningSummary     *bool                      `json:"reasoning_summary,omitempty" yaml:"reasoning_summary,omitempty"`
	ReasoningSummaryWait *bool                      `json:"reasoning_summary_wait,omitempty" yaml:"reasoning_summary_wait,omitempty"`
	Temperature          *float64                   `json:"temperature,omitempty" yaml:"temperature,omitempty"`
	StopSequences        []string                   `json:"stop,omitempty" yaml:"stop,omitempty"`
	ToolChoice           *ToolChoice                `json:"tool_choice,omitempty" yaml:"tool_choice,omitempty"`
	ResponseFormat       *TextFormat                `json:"response_format,omitempty" yaml:"response_format,omitempty"`
	StrictTools          *bool                      `json:"-" yaml:"strict_tools,omitempty"`
	ExtraBody            map[string]json.RawMessage `json:"-" yaml:"-"`
}
    Options configures Mercury chat completions. New snapshots all values.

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
    MarshalJSON encodes Mercury's string or named-function choice.
```
