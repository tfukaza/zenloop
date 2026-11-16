package inception

import (
	"encoding/json"
	"fmt"

	"github.com/tfukaza/zenloop/sdk/provider/internal/providerutil"
)

// Options configures Mercury chat completions. New snapshots all values.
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

// ToolChoice selects auto, none, required, or a named function.
type ToolChoice struct {
	Type string `yaml:"type"`
	Name string `yaml:"name"`
}

// MarshalJSON encodes Mercury's string or named-function choice.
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
	if o.Temperature != nil && (*o.Temperature < 0.5 || *o.Temperature > 1) {
		return nil, fmt.Errorf("temperature must be between 0.5 and 1")
	}
	return providerutil.Options(o, o.ExtraBody,
		"model", "messages", "tools", "max_tokens", "max_completion_tokens", "stream", "stream_options",
		"diffusing", "realtime", "n", "extra_body", "store", "background", "previous_response_id", "conversation")
}
