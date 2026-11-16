package openai

import (
	"encoding/json"
	"fmt"

	"github.com/tfukaza/zenloop/sdk/provider/internal/providerutil"
)

// Options configures Responses requests. Omitted fields use provider defaults.
// New snapshots all values; subsequent caller mutations have no effect.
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
type ReasoningOptions struct {
	Summary string `json:"summary,omitempty" yaml:"summary,omitempty"`
	Context string `json:"context,omitempty" yaml:"context,omitempty"`
}
type TextOptions struct {
	Verbosity string      `json:"verbosity,omitempty" yaml:"verbosity,omitempty"`
	Format    *TextFormat `json:"format,omitempty" yaml:"format,omitempty"`
}
type TextFormat struct {
	Type   string         `json:"type" yaml:"type,omitempty"`
	Name   string         `json:"name,omitempty" yaml:"name,omitempty"`
	Schema map[string]any `json:"schema,omitempty" yaml:"schema,omitempty"`
	Strict *bool          `json:"strict,omitempty" yaml:"strict,omitempty"`
}

// ToolChoice selects auto, none, required, or a named function.
type ToolChoice struct {
	Type string `yaml:"type"`
	Name string `yaml:"name"`
}

func (c ToolChoice) MarshalJSON() ([]byte, error) {
	if c.Type == "function" {
		if c.Name == "" {
			return nil, fmt.Errorf("function tool choice requires a name")
		}
		return json.Marshal(map[string]string{"type": "function", "name": c.Name})
	}
	if c.Name != "" {
		return nil, fmt.Errorf("tool name requires function choice")
	}
	return json.Marshal(c.Type)
}

type PromptCacheOptions struct {
	Mode                 string `json:"mode,omitempty" yaml:"mode,omitempty"`
	TTL                  string `json:"ttl,omitempty" yaml:"ttl,omitempty"`
	ComparisonResponseID string `json:"comparison_response_id,omitempty" yaml:"comparison_response_id,omitempty"`
}

func (o Options) freeze() (map[string]json.RawMessage, error) {
	if o.Temperature != nil && (*o.Temperature < 0 || *o.Temperature > 2) {
		return nil, fmt.Errorf("temperature must be between 0 and 2")
	}
	if o.TopP != nil && (*o.TopP < 0 || *o.TopP > 1) {
		return nil, fmt.Errorf("top_p must be between 0 and 1")
	}
	fields, err := providerutil.Options(o, o.ExtraBody, "model", "input", "instructions", "tools", "max_output_tokens", "store", "stream", "stream_options", "background", "previous_response_id", "conversation", "include", "context_management", "prompt", "generate")
	if err != nil {
		return nil, err
	}
	var cache map[string]json.RawMessage
	if json.Unmarshal(fields["prompt_cache_options"], &cache) == nil {
		if raw, present := cache["prewarm"]; present {
			var prewarm bool
			if json.Unmarshal(raw, &prewarm) != nil || prewarm {
				return nil, fmt.Errorf("cache prewarming is not supported by the agent loop")
			}
		}
	}
	return fields, nil
}
