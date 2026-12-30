package openai

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/internal/wire"
)

// DecisionModelConfig selects a native Decisions model independently of generation.
type DecisionModelConfig struct {
	Model   string
	Options DecisionOptions
}

// DecisionOptions configures the Decisions endpoint. Selection snapshots all fields.
type DecisionOptions struct {
	PromptCacheKey     string                     `json:"prompt_cache_key,omitempty"`
	PromptCacheOptions *DecisionCacheOptions      `json:"prompt_cache_options,omitempty"`
	SafetyIdentifier   string                     `json:"safety_identifier,omitempty"`
	ExtraBody          map[string]json.RawMessage `json:"-"`
}

// DecisionCacheOptions contains the Decisions endpoint's native cache controls.
type DecisionCacheOptions struct {
	Mode string `json:"mode,omitempty"`
	TTL  string `json:"ttl,omitempty"`
}

// DecisionModel is immutable and safe for concurrent Decide calls. It retains no history.
type DecisionModel struct {
	client  wire.HTTP
	name    string
	options map[string]json.RawMessage
}

// SelectDecisionModel validates and snapshots settings without I/O or credential resolution.
func (c *Client) SelectDecisionModel(cfg DecisionModelConfig) (*DecisionModel, error) {
	if strings.TrimSpace(cfg.Model) == "" {
		return nil, fmt.Errorf("openai: decision model ID is required")
	}
	fields, err := wire.Options(cfg.Options, cfg.Options.ExtraBody, "model", "input", "questions")
	if err != nil {
		return nil, fmt.Errorf("openai: decision options: %w", err)
	}
	base := c.config.BaseURL
	if base == "" {
		base = officialBaseURL
	}
	return &DecisionModel{name: cfg.Model, options: fields, client: wire.HTTP{BaseURL: base, Connection: c.config.Connection, Provider: providerID, Client: c.config.HTTPClient, Headers: c.headers}}, nil
}

// ModelID returns the configured model ID without I/O.
func (m *DecisionModel) ModelID() string { return m.name }

// ProviderID identifies the native protocol.
func (m *DecisionModel) ProviderID() string { return providerID }

// ConnectionConfig returns an owned connection-policy snapshot.
func (m *DecisionModel) ConnectionConfig() provider.ConnectionConfig {
	return m.client.Connection.Clone()
}

// Decide evaluates a read-only request in one HTTP call. Mutable response fields
// belong to the caller. The caller must not mutate requests during a call.
func (m *DecisionModel) Decide(ctx context.Context, req DecisionRequest) (DecisionResponse, error) {
	if ctx == nil {
		return DecisionResponse{}, fmt.Errorf("openai: context is required")
	}
	if err := ctx.Err(); err != nil {
		return DecisionResponse{}, err
	}
	if err := req.validate(); err != nil {
		return DecisionResponse{}, fmt.Errorf("openai: decision request: %w", err)
	}
	body, err := m.client.Post(ctx, "decisions", map[string]any{"model": m.name, "input": req.Input, "questions": req.Questions}, m.options)
	if err != nil {
		return DecisionResponse{}, err
	}
	var out DecisionResponse
	if err = json.Unmarshal(body, &out); err != nil {
		return DecisionResponse{}, fmt.Errorf("openai: decode decision: %w", err)
	}
	var envelope map[string]json.RawMessage
	_ = json.Unmarshal(body, &envelope)
	if out.Model == "" || out.Answers == nil || len(out.Answers) != len(req.Questions) || len(envelope["usage"]) == 0 || bytes.Equal(envelope["usage"], []byte("null")) {
		return DecisionResponse{}, fmt.Errorf("openai: incomplete decision response")
	}
	var usage map[string]json.RawMessage
	if json.Unmarshal(envelope["usage"], &usage) != nil {
		return DecisionResponse{}, fmt.Errorf("openai: malformed decision usage")
	}
	for _, key := range []string{"input_tokens", "output_tokens", "total_tokens"} {
		if len(usage[key]) == 0 || bytes.Equal(usage[key], []byte("null")) {
			return DecisionResponse{}, fmt.Errorf("openai: missing decision usage %s", key)
		}
	}
	for i, a := range out.Answers {
		q := req.Questions[i]
		if (a.Name == nil && q.Name != "") || (a.Name != nil && *a.Name != q.Name) {
			return DecisionResponse{}, fmt.Errorf("openai: decision answer name mismatch at %d", i)
		}
		if a.Type != "refusal" && a.Type != q.Type {
			return DecisionResponse{}, fmt.Errorf("openai: decision answer type mismatch at %d", i)
		}
		switch a.Type {
		case "predicate":
			if a.Probability == nil {
				return DecisionResponse{}, fmt.Errorf("openai: missing predicate probability")
			}
		case "choice":
			var choice any
			if json.Unmarshal(a.Choice, &choice) != nil {
				return DecisionResponse{}, fmt.Errorf("openai: invalid choice answer")
			}
			switch choice.(type) {
			case string, bool:
			default:
				return DecisionResponse{}, fmt.Errorf("openai: choice must be string or boolean")
			}
			if a.Confidence == nil || a.Probabilities == nil {
				return DecisionResponse{}, fmt.Errorf("openai: incomplete choice answer")
			}
		case "score":
			if a.Score == nil || a.Confidence == nil || a.Probabilities == nil {
				return DecisionResponse{}, fmt.Errorf("openai: incomplete score answer")
			}
		}
	}
	out.Raw = bytes.Clone(body)
	return out, nil
}

// DecisionRequest supplies native input and ordered independent questions.
type DecisionRequest struct {
	Input     DecisionInput      `json:"input"`
	Questions []DecisionQuestion `json:"questions"`
}

// DecisionInput is either Text or ordered Items. Exactly one must be supplied.
type DecisionInput struct {
	Text  *string
	Items []DecisionInputItem
}

// MarshalJSON encodes the native string-or-items union.
func (v DecisionInput) MarshalJSON() ([]byte, error) {
	if (v.Text == nil) == (v.Items == nil) {
		return nil, fmt.Errorf("provide exactly one decision input variant")
	}
	if v.Text != nil {
		return json.Marshal(*v.Text)
	}
	return json.Marshal(v.Items)
}

// DecisionContent is either Text or Parts. Exactly one must be supplied.
type DecisionContent struct {
	Text  *string
	Parts []DecisionPart
}

// MarshalJSON encodes a native string-or-content-parts union.
func (v DecisionContent) MarshalJSON() ([]byte, error) {
	if (v.Text == nil) == (v.Parts == nil) {
		return nil, fmt.Errorf("provide exactly one decision content variant")
	}
	if v.Text != nil {
		return json.Marshal(*v.Text)
	}
	return json.Marshal(v.Parts)
}

// DecisionPart represents a native input_text, input_image, input_json,
// output_text, or refusal part. Data preserves arbitrary JSON number syntax.
type DecisionPart struct {
	Type                  string                   `json:"type"`
	Text                  string                   `json:"text,omitempty"`
	ImageURL              string                   `json:"image_url,omitempty"`
	Detail                string                   `json:"detail,omitempty"`
	Data                  json.RawMessage          `json:"data,omitempty"`
	Refusal               string                   `json:"refusal,omitempty"`
	PromptCacheBreakpoint *DecisionCacheBreakpoint `json:"prompt_cache_breakpoint,omitempty"`
}

// DecisionCacheBreakpoint marks a reusable shared-input boundary.
type DecisionCacheBreakpoint struct {
	Mode string `json:"mode"`
}

// DecisionInputItem represents a native message, function call, custom tool call,
// or matching output. Arguments and Input are the native string payloads.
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

// DecisionQuestion represents a native predicate, choice, or score question.
type DecisionQuestion struct {
	Type         string           `json:"type"`
	Name         string           `json:"name,omitempty"`
	Instructions DecisionContent  `json:"instructions"`
	Choices      []DecisionChoice `json:"choices,omitempty"`
	Levels       []DecisionLevel  `json:"levels,omitempty"`
}

// DecisionChoice is a native string-or-boolean value and its description.
type DecisionChoice struct {
	Value       json.RawMessage `json:"value"`
	Description string          `json:"description,omitempty"`
}

// DecisionLevel describes an ordered score level; its array position is its value.
type DecisionLevel struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

// DecisionResponse retains native answers and usage alongside the complete response.
type DecisionResponse struct {
	Model   string           `json:"model"`
	Answers []DecisionAnswer `json:"answers"`
	Usage   DecisionUsage    `json:"usage"`
	Raw     json.RawMessage  `json:"-"`
}

// DecisionAnswer is a tagged native predicate, choice, score, or refusal.
// Nil numeric pointers denote absent fields, distinct from explicit zero.
type DecisionAnswer struct {
	Type          string                `json:"type"`
	Name          *string               `json:"name"`
	Probability   *float64              `json:"probability,omitempty"`
	Choice        json.RawMessage       `json:"choice,omitempty"`
	Confidence    *float64              `json:"confidence,omitempty"`
	Score         *float64              `json:"score,omitempty"`
	Probabilities []DecisionProbability `json:"probabilities,omitempty"`
}

// DecisionProbability retains a native choice value or score index and probability.
type DecisionProbability struct {
	Value       json.RawMessage `json:"value"`
	Label       string          `json:"label,omitempty"`
	Probability float64         `json:"probability"`
}

// DecisionUsage retains provider-native token totals without synthesizing counters.
type DecisionUsage struct {
	InputTokens         int64                       `json:"input_tokens"`
	OutputTokens        int64                       `json:"output_tokens"`
	TotalTokens         int64                       `json:"total_tokens"`
	InputTokensDetails  *DecisionInputTokenDetails  `json:"input_tokens_details,omitempty"`
	OutputTokensDetails *DecisionOutputTokenDetails `json:"output_tokens_details,omitempty"`
}

// DecisionInputTokenDetails distinguishes unreported counters from zero.
type DecisionInputTokenDetails struct {
	CachedTokens     *int64 `json:"cached_tokens,omitempty"`
	CacheWriteTokens *int64 `json:"cache_write_tokens,omitempty"`
}

// DecisionOutputTokenDetails contains the native reasoning count when reported.
type DecisionOutputTokenDetails struct {
	ReasoningTokens *int64 `json:"reasoning_tokens,omitempty"`
}

func (r DecisionRequest) validate() error {
	if err := validateDecisionItems(r.Input.Items); err != nil {
		return err
	}
	if _, err := r.Input.MarshalJSON(); err != nil {
		return err
	}
	if len(r.Questions) < 1 || len(r.Questions) > 400 {
		return fmt.Errorf("provide 1–400 questions")
	}
	for _, q := range r.Questions {
		for _, p := range q.Instructions.Parts {
			if p.PromptCacheBreakpoint != nil {
				return fmt.Errorf("question instructions cannot contain cache breakpoints")
			}
		}
		if _, err := q.Instructions.MarshalJSON(); err != nil {
			return err
		}
		switch q.Type {
		case "predicate":
			if len(q.Choices) > 0 || len(q.Levels) > 0 {
				return fmt.Errorf("predicate cannot contain choices or levels")
			}
		case "choice":
			if len(q.Choices) < 2 || len(q.Choices) > 255 || len(q.Levels) > 0 {
				return fmt.Errorf("choice requires 2–255 choices and no levels")
			}
			seen := map[string]bool{}
			for _, c := range q.Choices {
				var v any
				if err := json.Unmarshal(c.Value, &v); err != nil {
					return fmt.Errorf("invalid choice value")
				}
				switch v.(type) {
				case string, bool:
				default:
					return fmt.Errorf("choice value must be string or boolean")
				}
				canonical, _ := json.Marshal(v)
				if seen[string(canonical)] {
					return fmt.Errorf("duplicate choice value")
				}
				seen[string(canonical)] = true
			}
		case "score":
			if len(q.Levels) < 2 || len(q.Levels) > 10 || len(q.Choices) > 0 {
				return fmt.Errorf("score requires 2–10 levels and no choices")
			}
		default:
			return fmt.Errorf("unsupported question type %q", q.Type)
		}
	}
	return nil
}

// MarshalJSON encodes each native part with its required fields, including empty text.
func (p DecisionPart) MarshalJSON() ([]byte, error) {
	fields := map[string]any{"type": p.Type}
	switch p.Type {
	case "input_text", "output_text":
		fields["text"] = p.Text
	case "input_image":
		if p.ImageURL == "" {
			return nil, fmt.Errorf("image URL is required")
		}
		fields["image_url"] = p.ImageURL
		if p.Detail != "" {
			fields["detail"] = p.Detail
		}
	case "input_json":
		var data any
		if err := json.Unmarshal(p.Data, &data); err != nil {
			return nil, fmt.Errorf("invalid JSON content")
		}
		switch data.(type) {
		case map[string]any, []any:
		default:
			return nil, fmt.Errorf("JSON content must be an object or array")
		}
		fields["data"] = p.Data
	case "refusal":
		fields["refusal"] = p.Refusal
	default:
		return nil, fmt.Errorf("invalid decision content part %q", p.Type)
	}
	if p.PromptCacheBreakpoint != nil {
		fields["prompt_cache_breakpoint"] = p.PromptCacheBreakpoint
	}
	return json.Marshal(fields)
}

func validateDecisionItems(items []DecisionInputItem) error {
	calls := map[string]string{}
	for _, item := range items {
		switch item.Type {
		case "message":
			switch item.Role {
			case "user", "developer", "system", "assistant":
			default:
				return fmt.Errorf("invalid decision message role")
			}
			if item.Content == nil {
				return fmt.Errorf("message content is required")
			}
			if _, err := item.Content.MarshalJSON(); err != nil {
				return err
			}
		case "function_call", "custom_tool_call":
			if item.CallID == "" || item.Name == "" || (item.Type == "function_call" && item.Arguments == nil) || (item.Type == "custom_tool_call" && item.Input == nil) {
				return fmt.Errorf("incomplete decision tool call")
			}
			if _, exists := calls[item.CallID]; exists {
				return fmt.Errorf("duplicate decision tool call ID")
			}
			calls[item.CallID] = item.Type
		case "function_call_output", "custom_tool_call_output":
			expected := "function_call"
			if item.Type == "custom_tool_call_output" {
				expected = "custom_tool_call"
			}
			if calls[item.CallID] != expected || item.Output == nil {
				return fmt.Errorf("tool output requires matching call and output")
			}
			if _, err := item.Output.MarshalJSON(); err != nil {
				return err
			}
		default:
			return fmt.Errorf("invalid decision input item %q", item.Type)
		}
	}
	return nil
}
