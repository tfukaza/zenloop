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

func (c *Client) ConnectionConfig() provider.ConnectionConfig
    ConnectionConfig returns an owned connection snapshot without retrieving
    credentials.

func (*Client) ProviderID() string
    ProviderID identifies the native protocol.

func (c *Client) SelectDecisionModel(cfg DecisionModelConfig) (*DecisionModel, error)
    SelectDecisionModel validates and snapshots settings without I/O or
    credential resolution.

func (c *Client) SelectModel(config model.Config) (model.Model, error)
    SelectModel validates and snapshots typed model settings without I/O.

type ClientConfig struct {
	BaseURL    string
	HTTPClient *http.Client
	Connection provider.ConnectionConfig
}
    ClientConfig configures reusable transport and authentication, separate from
    models.

type DecisionAnswer struct {
	Type          string                `json:"type"`
	Name          *string               `json:"name"`
	Probability   *float64              `json:"probability,omitempty"`
	Choice        json.RawMessage       `json:"choice,omitempty"`
	Confidence    *float64              `json:"confidence,omitempty"`
	Score         *float64              `json:"score,omitempty"`
	Probabilities []DecisionProbability `json:"probabilities,omitempty"`
}
    DecisionAnswer is a tagged native predicate, choice, score, or refusal.
    Nil numeric pointers denote absent fields, distinct from explicit zero.

type DecisionCacheBreakpoint struct {
	Mode string `json:"mode"`
}
    DecisionCacheBreakpoint marks a reusable shared-input boundary.

type DecisionCacheOptions struct {
	Mode string `json:"mode,omitempty"`
	TTL  string `json:"ttl,omitempty"`
}
    DecisionCacheOptions contains the Decisions endpoint's native cache
    controls.

type DecisionChoice struct {
	Value       json.RawMessage `json:"value"`
	Description string          `json:"description,omitempty"`
}
    DecisionChoice is a native string-or-boolean value and its description.

type DecisionContent struct {
	Text  *string
	Parts []DecisionPart
}
    DecisionContent is either Text or Parts. Exactly one must be supplied.

func (v DecisionContent) MarshalJSON() ([]byte, error)
    MarshalJSON encodes a native string-or-content-parts union.

type DecisionInput struct {
	Text  *string
	Items []DecisionInputItem
}
    DecisionInput is either Text or ordered Items. Exactly one must be supplied.

func (v DecisionInput) MarshalJSON() ([]byte, error)
    MarshalJSON encodes the native string-or-items union.

type DecisionInputItem struct {
	Type      string           `json:"type"`
	Role      string           `json:"role,omitempty"`
	Content   *DecisionContent `json:"content,omitempty"`
	Phase     string           `json:"phase,omitempty"`
	ID        string           `json:"id,omitempty"`
	CallID    string           `json:"call_id,omitempty"`
	Name      string           `json:"name,omitempty"`
	Namespace string           `json:"namespace,omitempty"`
	Status    string           `json:"status,omitempty"`
	Arguments *string          `json:"arguments,omitempty"`
	Input     *string          `json:"input,omitempty"`
	Output    *DecisionContent `json:"output,omitempty"`
}
    DecisionInputItem represents a native message, function call, custom
    tool call, or matching output. Arguments and Input are the native string
    payloads.

type DecisionInputTokenDetails struct {
	CachedTokens     *int64 `json:"cached_tokens,omitempty"`
	CacheWriteTokens *int64 `json:"cache_write_tokens,omitempty"`
}
    DecisionInputTokenDetails distinguishes unreported counters from zero.

type DecisionLevel struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}
    DecisionLevel describes an ordered score level; its array position is its
    value.

type DecisionModel struct {
	// Has unexported fields.
}
    DecisionModel is immutable and safe for concurrent Decide calls. It retains
    no history.

func (m *DecisionModel) ConnectionConfig() provider.ConnectionConfig
    ConnectionConfig returns an owned connection-policy snapshot.

func (m *DecisionModel) Decide(ctx context.Context, req DecisionRequest) (DecisionResponse, error)
    Decide evaluates a read-only request in one HTTP call. Mutable response
    fields belong to the caller. The caller must not mutate requests during a
    call.

func (m *DecisionModel) ModelID() string
    ModelID returns the configured model ID without I/O.

func (m *DecisionModel) ProviderID() string
    ProviderID identifies the native protocol.

type DecisionModelConfig struct {
	Model   string
	Options DecisionOptions
}
    DecisionModelConfig selects a native Decisions model independently of
    generation.

type DecisionOptions struct {
	PromptCacheKey     string                     `json:"prompt_cache_key,omitempty"`
	PromptCacheOptions *DecisionCacheOptions      `json:"prompt_cache_options,omitempty"`
	SafetyIdentifier   string                     `json:"safety_identifier,omitempty"`
	ExtraBody          map[string]json.RawMessage `json:"-"`
}
    DecisionOptions configures the Decisions endpoint. Selection snapshots all
    fields.

type DecisionOutputTokenDetails struct {
	ReasoningTokens *int64 `json:"reasoning_tokens,omitempty"`
}
    DecisionOutputTokenDetails contains the native reasoning count when
    reported.

type DecisionPart struct {
	Type                  string                   `json:"type"`
	Text                  string                   `json:"text,omitempty"`
	ImageURL              string                   `json:"image_url,omitempty"`
	Detail                string                   `json:"detail,omitempty"`
	Data                  json.RawMessage          `json:"data,omitempty"`
	Refusal               string                   `json:"refusal,omitempty"`
	PromptCacheBreakpoint *DecisionCacheBreakpoint `json:"prompt_cache_breakpoint,omitempty"`
}
    DecisionPart represents a native input_text, input_image, input_json,
    output_text, or refusal part. Data preserves arbitrary JSON number syntax.

func (p DecisionPart) MarshalJSON() ([]byte, error)
    MarshalJSON encodes each native part with its required fields, including
    empty text.

type DecisionProbability struct {
	Value       json.RawMessage `json:"value"`
	Label       string          `json:"label,omitempty"`
	Probability float64         `json:"probability"`
}
    DecisionProbability retains a native choice value or score index and
    probability.

type DecisionQuestion struct {
	Type         string           `json:"type"`
	Name         string           `json:"name,omitempty"`
	Instructions DecisionContent  `json:"instructions"`
	Choices      []DecisionChoice `json:"choices,omitempty"`
	Levels       []DecisionLevel  `json:"levels,omitempty"`
}
    DecisionQuestion represents a native predicate, choice, or score question.

type DecisionRequest struct {
	Input     DecisionInput      `json:"input"`
	Questions []DecisionQuestion `json:"questions"`
}
    DecisionRequest supplies native input and ordered independent questions.

type DecisionResponse struct {
	Model   string           `json:"model"`
	Answers []DecisionAnswer `json:"answers"`
	Usage   DecisionUsage    `json:"usage"`
	Raw     json.RawMessage  `json:"-"`
}
    DecisionResponse retains native answers and usage alongside the complete
    response.

type DecisionUsage struct {
	InputTokens         int64                       `json:"input_tokens"`
	OutputTokens        int64                       `json:"output_tokens"`
	TotalTokens         int64                       `json:"total_tokens"`
	InputTokensDetails  *DecisionInputTokenDetails  `json:"input_tokens_details,omitempty"`
	OutputTokensDetails *DecisionOutputTokenDetails `json:"output_tokens_details,omitempty"`
}
    DecisionUsage retains provider-native token totals without synthesizing
    counters.

type Model struct {
	// Has unexported fields.
}

func (m *Model) ConnectionConfig() provider.ConnectionConfig
    ConnectionConfig returns an owned snapshot of this model's connection
    policy.

func (m *Model) CountInputTokens(ctx context.Context, req model.Request) (model.TokenCount, error)
    CountInputTokens counts the complete native input without generating output.

func (m *Model) Generate(ctx context.Context, req model.Request) (model.Response, error)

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
