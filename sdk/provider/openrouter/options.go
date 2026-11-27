package openrouter

import (
	"encoding/json"
	"fmt"

	"github.com/tfukaza/zenloop/sdk/provider/internal/providerutil"
)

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
	if c.Type == "function" {
		if c.Name == "" {
			return nil, fmt.Errorf("function tool choice requires a name")
		}
		return json.Marshal(struct {
			Type     string            `json:"type" yaml:"type,omitempty"`
			Function map[string]string `json:"function" yaml:"function,omitempty"`
		}{Type: "function", Function: map[string]string{"name": c.Name}})
	}
	if c.Name != "" {
		return nil, fmt.Errorf("tool name requires function choice")
	}
	switch c.Type {
	case "auto", "none", "required":
		return json.Marshal(c.Type)
	default:
		return nil, fmt.Errorf("unsupported tool choice %q", c.Type)
	}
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
	return providerutil.Options(o, o.ExtraBody,
		"model", "messages", "tools", "max_tokens", "max_completion_tokens", "stream", "stream_options",
		"diffusing", "realtime", "n", "extra_body", "store", "background", "previous_response_id", "conversation")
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
