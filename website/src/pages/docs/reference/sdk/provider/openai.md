---
layout: ../../../../../layouts/Docs.astro
title: "sdk/provider/openai API"
---

# sdk/provider/openai API


Import `github.com/tfukaza/zenloop/sdk/provider/openai`. This reference includes all exported declarations and their source comments.

[Source](https://github.com/tfukaza/zenloop/tree/main/sdk/provider/openai)

```go
package openai // import "github.com/tfukaza/zenloop/sdk/provider/openai"

Package openai adapts the OpenAI Responses HTTP API. Importing this package
selects OpenAI; neither the core nor other adapters import it.

TYPES

type Client struct {
	// Has unexported fields.
}
    Client owns immutable connection settings. It supports concurrent use.

func NewClient(cfg ClientConfig) (*Client, error)
    NewClient snapshots connection settings without retrieving secrets or making
    requests.

func (c *Client) BindModel(config model.Config) (model.Model, error)
    BindModel validates and snapshots typed model settings without I/O.

func (c *Client) ConnectionConfig() provider.ConnectionConfig
    ConnectionConfig returns an owned connection snapshot without retrieving
    credentials.

func (*Client) ProviderID() string
    ProviderID identifies the native protocol.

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

func (m *Model) ConnectionConfig() provider.ConnectionConfig
    ConnectionConfig returns an owned snapshot of this model's connection
    policy.

func (m *Model) CountInputTokens(ctx context.Context, req model.Request) (model.TokenCount, error)
    CountInputTokens counts the complete native input without generating output.

func (m *Model) Generate(ctx context.Context, req model.Request) (model.Response, error)

func (m *Model) InputContextWindow() int64
    InputContextWindow returns usable input tokens without I/O, or zero if
    unknown. This metadata does not enable SDK compaction.

func (m *Model) ModelID() string
    ModelID returns the configured model identifier without performing I/O.

func (m *Model) ResetContext(ctx context.Context, messages []model.Message) ([]model.Message, error)
    ResetContext explicitly starts a new prefix using visible text and tool
    exchanges. Native reasoning/replay is discarded only in this returned copy.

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
    ModelConfig selects typed generation settings, separate from connection
    credentials.

func (ModelConfig) ProviderID() string
    ProviderID identifies the typed model configuration's provider.

type Options struct {
	Reasoning            *ReasoningOptions          `json:"reasoning,omitempty" yaml:"reasoning,omitempty"`
	Text                 *TextOptions               `json:"text,omitempty" yaml:"text,omitempty"`
	Temperature          *float64                   `json:"temperature,omitempty" yaml:"temperature,omitempty"`
	TopP                 *float64                   `json:"top_p,omitempty" yaml:"top_p,omitempty"`
	ParallelToolCalls    *bool                      `json:"parallel_tool_calls,omitempty" yaml:"parallel_tool_calls,omitempty"`
	ToolChoice           *ToolChoice                `json:"tool_choice,omitempty" yaml:"tool_choice,omitempty"`
	StrictTools          *bool                      `json:"-" yaml:"strict_tools,omitempty"`
	ServiceTier          string                     `json:"service_tier,omitempty" yaml:"service_tier,omitempty"`
	PromptCacheKey       string                     `json:"prompt_cache_key,omitempty" yaml:"prompt_cache_key,omitempty"`
	PromptCacheOptions   *PromptCacheOptions        `json:"prompt_cache_options,omitempty" yaml:"prompt_cache_options,omitempty"`
	PromptCacheRetention string                     `json:"prompt_cache_retention,omitempty" yaml:"prompt_cache_retention,omitempty"`
	ExtraBody            map[string]json.RawMessage `json:"-" yaml:"-"`
}
    Options configures Responses requests. Omitted fields use provider defaults.
    New snapshots all values; subsequent caller mutations have no effect.

type PromptCacheOptions struct {
	Mode                 string `json:"mode,omitempty" yaml:"mode,omitempty"`
	TTL                  string `json:"ttl,omitempty" yaml:"ttl,omitempty"`
	ComparisonResponseID string `json:"comparison_response_id,omitempty" yaml:"comparison_response_id,omitempty"`
}

type ReasoningOptions struct {
	Summary string `json:"summary,omitempty" yaml:"summary,omitempty"`
	Context string `json:"context,omitempty" yaml:"context,omitempty"`
}

type TextFormat struct {
	Type   string         `json:"type" yaml:"type,omitempty"`
	Name   string         `json:"name,omitempty" yaml:"name,omitempty"`
	Schema map[string]any `json:"schema,omitempty" yaml:"schema,omitempty"`
	Strict *bool          `json:"strict,omitempty" yaml:"strict,omitempty"`
}

type TextOptions struct {
	Verbosity string      `json:"verbosity,omitempty" yaml:"verbosity,omitempty"`
	Format    *TextFormat `json:"format,omitempty" yaml:"format,omitempty"`
}

type ToolChoice struct {
	Type string `yaml:"type"`
	Name string `yaml:"name"`
}
    ToolChoice selects auto, none, required, or a named function.

func (c ToolChoice) MarshalJSON() ([]byte, error)
```
