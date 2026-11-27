---
layout: ../../../../../layouts/Docs.astro
title: "sdk/provider/anthropic API"
---

# sdk/provider/anthropic API


Import `github.com/tfukaza/zenloop/sdk/provider/anthropic`. This reference includes all exported declarations and their source comments.

[Source](https://github.com/tfukaza/zenloop/tree/main/sdk/provider/anthropic)

```go
package anthropic // import "github.com/tfukaza/zenloop/sdk/provider/anthropic"

Package anthropic adapts Claude's Messages API using direct HTTP requests.

TYPES

type BlockBinding struct {
	PrefixMismatchBehavior string `json:"prefix_mismatch_behavior" yaml:"prefix_mismatch_behavior,omitempty"`
}

type CacheOptions struct {
	Type string `json:"type" yaml:"type,omitempty"`
	TTL  string `json:"ttl,omitempty" yaml:"ttl,omitempty"`
}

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
    New freezes options and constructs a Messages adapter without making
    requests. SelectModel validates and snapshots typed model settings without
    I/O.

type ClientConfig struct {
	BaseURL    string
	HTTPClient *http.Client
	Connection provider.ConnectionConfig
}
    ClientConfig configures reusable transport and authentication, separate from
    models.

type JSONFormat struct {
	Type   string         `json:"type" yaml:"type,omitempty"`
	Schema map[string]any `json:"schema" yaml:"schema,omitempty"`
}

type Model struct {
	// Has unexported fields.
}
    Model is a stateless, concurrent-safe Claude adapter.

func (m *Model) ConnectionConfig() provider.ConnectionConfig
    ConnectionConfig returns an owned snapshot of this model's connection
    policy.

func (m *Model) CountInputTokens(ctx context.Context, req model.Request) (model.TokenCount, error)
    CountInputTokens counts the complete native input without generating output.

func (m *Model) Generate(ctx context.Context, req model.Request) (model.Response, error)
    Generate sends the complete client-managed conversation in one Messages
    call.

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
    ResetContext removes stale thinking from copied native content at an
    explicit prefix reset. Manual thinking cannot reset an active tool
    continuation.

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
    ModelConfig selects typed generation settings, separate from connection
    credentials.

func (ModelConfig) ProviderID() string
    ProviderID identifies the typed model configuration's provider.

type Options struct {
	Thinking      *ThinkingOptions `json:"thinking,omitempty" yaml:"thinking,omitempty"`
	OutputConfig  *OutputOptions   `json:"output_config,omitempty" yaml:"output_config,omitempty"`
	ToolChoice    *ToolChoice      `json:"tool_choice,omitempty" yaml:"tool_choice,omitempty"`
	Temperature   *float64         `json:"temperature,omitempty" yaml:"temperature,omitempty"`
	TopP          *float64         `json:"top_p,omitempty" yaml:"top_p,omitempty"`
	TopK          *int64           `json:"top_k,omitempty" yaml:"top_k,omitempty"`
	StopSequences []string         `json:"stop_sequences,omitempty" yaml:"stop_sequences,omitempty"`
	ServiceTier   string           `json:"service_tier,omitempty" yaml:"service_tier,omitempty"`
	// CacheControl overrides the default ephemeral five-minute cache. An omitted Type uses ephemeral.
	CacheControl *CacheOptions `json:"cache_control,omitempty" yaml:"cache_control,omitempty"`
	// DisablePromptCaching opts out of automatic prefix caching. It conflicts with CacheControl.
	DisablePromptCaching bool                       `json:"-" yaml:"disable_prompt_caching,omitempty"`
	StrictTools          *bool                      `json:"-" yaml:"strict_tools,omitempty"`
	Betas                []string                   `json:"-" yaml:"betas,omitempty"`
	ExtraBody            map[string]json.RawMessage `json:"-" yaml:"-"`
}
    Options configures Messages requests. New snapshots all values.

type OutputOptions struct {
	Format *JSONFormat `json:"format,omitempty" yaml:"format,omitempty"`
}

type ThinkingOptions struct {
	Type         string        `json:"type" yaml:"type,omitempty"`
	BudgetTokens *int64        `json:"budget_tokens,omitempty" yaml:"budget_tokens,omitempty"`
	Display      string        `json:"display,omitempty" yaml:"display,omitempty"`
	BlockBinding *BlockBinding `json:"block_binding,omitempty" yaml:"block_binding,omitempty"`
}

type ToolChoice struct {
	Type                   string `json:"type" yaml:"type,omitempty"`
	Name                   string `json:"name,omitempty" yaml:"name,omitempty"`
	DisableParallelToolUse *bool  `json:"disable_parallel_tool_use,omitempty" yaml:"disable_parallel_tool_use,omitempty"`
}
```
