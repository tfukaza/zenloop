package google

import (
	"encoding/json"
	"fmt"

	"github.com/tfukaza/zenloop/sdk/provider/internal/providerutil"
)

// Options configures stateless Interactions. Budgets and explicit caching from
// generateContent are deliberately not represented. New snapshots all values.
type Options struct {
	ThinkingSummaries string                     `json:"thinking_summaries,omitempty" yaml:"thinking_summaries,omitempty"`
	Seed              *int                       `json:"seed,omitempty" yaml:"seed,omitempty"`
	StopSequences     []string                   `json:"stop_sequences,omitempty" yaml:"stop_sequences,omitempty"`
	ToolChoice        *ToolChoice                `json:"tool_choice,omitempty" yaml:"tool_choice,omitempty"`
	ResponseFormat    *TextFormat                `json:"-" yaml:"response_format,omitempty"`
	ServiceTier       string                     `json:"-" yaml:"service_tier,omitempty"`
	ExtraBody         map[string]json.RawMessage `json:"-" yaml:"-"`
}

// ToolChoice selects a mode, optionally restricted to named functions.
type ToolChoice struct {
	Mode             string   `json:"mode" yaml:"mode,omitempty"`
	AllowedFunctions []string `json:"tools,omitempty" yaml:"tools,omitempty"`
}

func (c ToolChoice) MarshalJSON() ([]byte, error) {
	if len(c.AllowedFunctions) == 0 {
		return json.Marshal(c.Mode)
	}
	return json.Marshal(map[string]any{"allowed_tools": map[string]any{"mode": c.Mode, "tools": c.AllowedFunctions}})
}

type TextFormat struct {
	Type     string         `json:"type" yaml:"type,omitempty"`
	MIMEType string         `json:"mime_type,omitempty" yaml:"mime_type,omitempty"`
	Schema   map[string]any `json:"schema,omitempty" yaml:"schema,omitempty"`
}

func (o Options) freeze() (map[string]json.RawMessage, error) {
	generation, err := providerutil.Object(o)
	if err != nil {
		return nil, err
	}
	fields := map[string]json.RawMessage{}
	if len(generation) > 0 {
		fields["generation_config"], _ = json.Marshal(generation)
	}
	if o.ResponseFormat != nil {
		fields["response_format"], err = json.Marshal(o.ResponseFormat)
		if err != nil {
			return nil, err
		}
	}
	if o.ServiceTier != "" {
		fields["service_tier"], _ = json.Marshal(o.ServiceTier)
	}
	if _, ok := o.ExtraBody["cached_content"]; ok {
		return nil, fmt.Errorf("Interactions does not support explicit caching")
	}
	if raw, ok := o.ExtraBody["generation_config"]; ok {
		var g map[string]json.RawMessage
		if err := json.Unmarshal(raw, &g); err != nil {
			return nil, err
		}
		if g == nil {
			return nil, fmt.Errorf("generation_config must be an object")
		}
		for _, key := range []string{"max_output_tokens", "thinking_budget", "thinking_config", "include_thoughts"} {
			if _, ok := g[key]; ok {
				return nil, fmt.Errorf("generation_config.%s is unsupported or owned by Zenloop", key)
			}
		}
	}
	for _, key := range []string{"model", "input", "system_instruction", "tools", "store", "stream", "background", "previous_interaction_id", "agent", "agent_config", "continuation_token", "environment", "webhook_config"} {
		if _, ok := o.ExtraBody[key]; ok {
			return nil, fmt.Errorf("option %q is owned by Zenloop", key)
		}
	}
	if err := providerutil.Merge(fields, o.ExtraBody); err != nil {
		return nil, err
	}
	return fields, nil
}
