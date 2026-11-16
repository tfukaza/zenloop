package anthropic

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/tfukaza/zenloop/sdk/provider/internal/providerutil"
)

// Options configures Messages requests. New snapshots all values.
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
type ThinkingOptions struct {
	Type         string        `json:"type" yaml:"type,omitempty"`
	BudgetTokens *int64        `json:"budget_tokens,omitempty" yaml:"budget_tokens,omitempty"`
	Display      string        `json:"display,omitempty" yaml:"display,omitempty"`
	BlockBinding *BlockBinding `json:"block_binding,omitempty" yaml:"block_binding,omitempty"`
}
type BlockBinding struct {
	PrefixMismatchBehavior string `json:"prefix_mismatch_behavior" yaml:"prefix_mismatch_behavior,omitempty"`
}
type OutputOptions struct {
	Format *JSONFormat `json:"format,omitempty" yaml:"format,omitempty"`
}
type JSONFormat struct {
	Type   string         `json:"type" yaml:"type,omitempty"`
	Schema map[string]any `json:"schema" yaml:"schema,omitempty"`
}
type ToolChoice struct {
	Type                   string `json:"type" yaml:"type,omitempty"`
	Name                   string `json:"name,omitempty" yaml:"name,omitempty"`
	DisableParallelToolUse *bool  `json:"disable_parallel_tool_use,omitempty" yaml:"disable_parallel_tool_use,omitempty"`
}
type CacheOptions struct {
	Type string `json:"type" yaml:"type,omitempty"`
	TTL  string `json:"ttl,omitempty" yaml:"ttl,omitempty"`
}

func (o Options) freeze(max int) (map[string]json.RawMessage, error) {
	fields, err := providerutil.Options(o, o.ExtraBody, "model", "messages", "system", "tools", "max_tokens", "stream", "context_management", "container", "mcp_servers")
	if err != nil {
		return nil, err
	}
	if err := freezeCacheControl(fields, o.DisablePromptCaching); err != nil {
		return nil, err
	}
	// Validate effective options, including nested extension fields.
	var effective struct {
		Thinking   *ThinkingOptions `json:"thinking" yaml:"thinking,omitempty"`
		ToolChoice *ToolChoice      `json:"tool_choice" yaml:"tool_choice,omitempty"`
	}
	b, _ := json.Marshal(fields)
	if err := json.Unmarshal(b, &effective); err != nil {
		return nil, err
	}
	t := effective.Thinking
	if t != nil {
		if t.Type == "disabled" || t.Type == "between_tools" {
			if t.BudgetTokens != nil || t.Display != "" || t.BlockBinding != nil {
				return nil, fmt.Errorf("%s thinking accepts no budget, display or binding", t.Type)
			}
		}
		if t.Type == "adaptive" && t.BudgetTokens != nil {
			return nil, fmt.Errorf("adaptive thinking does not accept a budget")
		}
		if t.Type == "enabled" {
			if t.BudgetTokens == nil || *t.BudgetTokens < 1024 {
				return nil, fmt.Errorf("manual thinking requires budget_tokens >= 1024")
			}
			interleaved := false
			for _, b := range o.Betas {
				if b == "interleaved-thinking-2025-05-14" {
					interleaved = true
				}
			}
			if !interleaved && *t.BudgetTokens >= int64(max) {
				return nil, fmt.Errorf("manual thinking budget must be below max output tokens")
			}
			if effective.ToolChoice != nil && effective.ToolChoice.Type != "auto" && effective.ToolChoice.Type != "none" {
				return nil, fmt.Errorf("manual thinking supports only auto or none tool choice")
			}
		}
	}
	if o.Temperature != nil && (*o.Temperature < 0 || *o.Temperature > 1) {
		return nil, fmt.Errorf("temperature must be between 0 and 1")
	}
	if o.TopP != nil && (*o.TopP < 0 || *o.TopP > 1) {
		return nil, fmt.Errorf("top_p must be between 0 and 1")
	}
	if o.TopK != nil && *o.TopK < 0 {
		return nil, fmt.Errorf("top_k must be nonnegative")
	}
	return fields, nil
}

// freezeCacheControl validates the merged configuration and supplies the default.
func freezeCacheControl(fields map[string]json.RawMessage, disabled bool) error {
	raw, exists := fields["cache_control"]
	if disabled {
		if exists {
			return fmt.Errorf("disable_prompt_caching conflicts with cache_control")
		}
		return nil
	}
	if !exists {
		fields["cache_control"] = json.RawMessage(`{"type":"ephemeral"}`)
		return nil
	}
	var options map[string]json.RawMessage
	if err := json.Unmarshal(raw, &options); err != nil || options == nil {
		return fmt.Errorf("cache_control must be an object")
	}
	for _, key := range []string{"type", "ttl"} {
		if value, ok := options[key]; ok {
			var text string
			if bytes.Equal(value, []byte("null")) || json.Unmarshal(value, &text) != nil {
				return fmt.Errorf("cache_control.%s must be a string", key)
			}
		}
	}
	kind := providerutil.String(options["type"])
	if kind == "" {
		options["type"] = json.RawMessage(`"ephemeral"`)
	} else if kind != "ephemeral" {
		return fmt.Errorf("cache_control.type must be ephemeral")
	}
	ttl := providerutil.String(options["ttl"])
	if ttl != "" && ttl != "5m" && ttl != "1h" {
		return fmt.Errorf("cache_control.ttl must be 5m or 1h")
	}
	frozen, err := json.Marshal(options)
	if err != nil {
		return err
	}
	fields["cache_control"] = frozen
	return nil
}
