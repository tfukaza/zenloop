---
layout: ../../../../../layouts/Docs.astro
title: "sdk/provider/google API"
---

# sdk/provider/google API


Import `github.com/tfukaza/zenloop/sdk/provider/google`. This reference includes all exported declarations and their source comments.

[Source](https://github.com/tfukaza/zenloop/tree/main/sdk/provider/google)

```go
package google // import "github.com/tfukaza/zenloop/sdk/provider/google"

Package google adapts the stateless Gemini Interactions API over HTTP.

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
    New snapshots configuration. An omitted source checks environment variables,
    then the keychain. SelectModel validates and snapshots typed model settings
    without I/O.

type ClientConfig struct {
	BaseURL    string
	HTTPClient *http.Client
	Connection provider.ConnectionConfig
}
    ClientConfig configures reusable transport and authentication, separate from
    models.

type Model struct {
	// Has unexported fields.
}
    Model is safe for concurrent calls and retains no conversation state.

func (m *Model) ConnectionConfig() provider.ConnectionConfig
    ConnectionConfig returns an owned snapshot of this model's connection
    policy.

func (m *Model) CountInputTokens(context.Context, model.Request) (model.TokenCount, error)
    CountInputTokens cannot count opaque Interactions replay through another
    API.

func (m *Model) Generate(ctx context.Context, req model.Request) (model.Response, error)
    Generate sends the complete working context without server-managed state.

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
    ResetContext starts a new prefix for portable histories. Retained native
    thought blocks cannot be discarded safely under Interactions' stateless
    replay contract, so those histories require a different context policy.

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
    ModelConfig selects typed generation settings, separate from connection
    credentials.

func (ModelConfig) ProviderID() string
    ProviderID identifies the typed model configuration's provider.

type Options struct {
	ThinkingSummaries string                     `json:"thinking_summaries,omitempty" yaml:"thinking_summaries,omitempty"`
	Seed              *int                       `json:"seed,omitempty" yaml:"seed,omitempty"`
	StopSequences     []string                   `json:"stop_sequences,omitempty" yaml:"stop_sequences,omitempty"`
	ToolChoice        *ToolChoice                `json:"tool_choice,omitempty" yaml:"tool_choice,omitempty"`
	ResponseFormat    *TextFormat                `json:"-" yaml:"response_format,omitempty"`
	ServiceTier       string                     `json:"-" yaml:"service_tier,omitempty"`
	ExtraBody         map[string]json.RawMessage `json:"-" yaml:"-"`
}
    Options configures stateless Interactions. Budgets and explicit caching from
    generateContent are deliberately not represented. New snapshots all values.

type TextFormat struct {
	Type     string         `json:"type" yaml:"type,omitempty"`
	MIMEType string         `json:"mime_type,omitempty" yaml:"mime_type,omitempty"`
	Schema   map[string]any `json:"schema,omitempty" yaml:"schema,omitempty"`
}

type ToolChoice struct {
	Mode             string   `json:"mode" yaml:"mode,omitempty"`
	AllowedFunctions []string `json:"tools,omitempty" yaml:"tools,omitempty"`
}
    ToolChoice selects a mode, optionally restricted to named functions.

func (c ToolChoice) MarshalJSON() ([]byte, error)
```
