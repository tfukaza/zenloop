package openai

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/internal/providerutil"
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
	client  providerutil.HTTP
	name    string
	options map[string]json.RawMessage
}

// SelectDecisionModel validates and snapshots settings without I/O or credential resolution.
func (c *Client) SelectDecisionModel(cfg DecisionModelConfig) (*DecisionModel, error) {
	if strings.TrimSpace(cfg.Model) == "" {
		return nil, fmt.Errorf("openai: decision model ID is required")
	}
	fields, err := providerutil.Options(cfg.Options, cfg.Options.ExtraBody, "model", "input", "questions")
	if err != nil {
		return nil, fmt.Errorf("openai: decision options: %w", err)
	}
	base := c.config.BaseURL
	if base == "" {
		base = "https://api.openai.com/v1"
	}
	return &DecisionModel{name: cfg.Model, options: fields, client: providerutil.HTTP{BaseURL: base, Connection: c.config.Connection, Provider: "openai", Client: c.config.HTTPClient, Headers: c.headers}}, nil
}

// ModelID returns the configured model ID without I/O.
func (m *DecisionModel) ModelID() string { return m.name }

// ProviderID identifies the native protocol.
func (m *DecisionModel) ProviderID() string { return "openai" }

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
