// Package typesafe adapts TypeSafe's stateless System One decision API.
package typesafe

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/internal/providerutil"
)

// ClientConfig configures reusable transport and authentication.
type ClientConfig struct {
	BaseURL    string
	HTTPClient *http.Client
	Connection provider.ConnectionConfig
}

// Client holds immutable connection settings and permits concurrent selection.
// HTTP clients and authentication callback captures remain application-owned.
type Client struct{ config ClientConfig }

// NewClient snapshots settings without resolving credentials or performing I/O.
func NewClient(cfg ClientConfig) (*Client, error) {
	if err := cfg.Connection.Validate(); err != nil {
		return nil, err
	}
	cfg.Connection = cfg.Connection.Clone()
	if cfg.Connection.Gateway != nil {
		if cfg.BaseURL != "" {
			return nil, fmt.Errorf("typesafe: gateway mode forbids base URL overrides")
		}
		cfg.BaseURL = cfg.Connection.Gateway.URL
	}
	if _, err := providerutil.Validate("client-validation", cfg.BaseURL, 1); err != nil {
		return nil, fmt.Errorf("typesafe: %w", err)
	}
	if cfg.BaseURL == "" {
		cfg.BaseURL = "https://api.typesafe.ai/v1"
	}
	return &Client{config: cfg}, nil
}

// ProviderID identifies the native protocol without I/O.
func (*Client) ProviderID() string { return "typesafe" }

// ConnectionConfig returns an owned configuration snapshot.
func (c *Client) ConnectionConfig() provider.ConnectionConfig { return c.config.Connection.Clone() }

// DecisionModelConfig selects an explicit model and provider-native options.
type DecisionModelConfig struct {
	Model   string
	Options DecisionOptions
}

// DecisionOptions configures System One features. Experimental features are off
// by default. ExtraBody cannot override model, state, questions, or assets.
type DecisionOptions struct {
	Images      bool                       `json:"-"`
	LongContext bool                       `json:"-"`
	ExtraBody   map[string]json.RawMessage `json:"-"`
}

// DecisionModel is immutable and supports concurrent stateless calls.
type DecisionModel struct {
	name    string
	images  bool
	client  providerutil.HTTP
	options map[string]json.RawMessage
}

// SelectDecisionModel validates and snapshots settings without I/O.
func (c *Client) SelectDecisionModel(cfg DecisionModelConfig) (*DecisionModel, error) {
	if strings.TrimSpace(cfg.Model) == "" {
		return nil, fmt.Errorf("typesafe: model ID is required")
	}
	options, err := providerutil.Options(struct{}{}, cfg.Options.ExtraBody, "model", "state", "questions", "assets")
	if err != nil {
		return nil, fmt.Errorf("typesafe: %w", err)
	}
	headers := http.Header{}
	if cfg.Options.Images {
		headers.Set("TypeSafe-Danger-Zone-Images", "true")
	}
	if cfg.Options.LongContext {
		headers.Set("TypeSafe-Danger-Zone-Long-Context", "true")
	}
	return &DecisionModel{name: cfg.Model, images: cfg.Options.Images, options: options, client: providerutil.HTTP{BaseURL: c.config.BaseURL, Client: c.config.HTTPClient, Connection: c.config.Connection, Provider: "typesafe", Headers: headers}}, nil
}

// ModelID returns the configured model identifier without I/O.
func (m *DecisionModel) ModelID() string { return m.name }

// ProviderID identifies the native protocol without I/O.
func (*DecisionModel) ProviderID() string { return "typesafe" }

// ConnectionConfig returns an owned configuration snapshot.
func (m *DecisionModel) ConnectionConfig() provider.ConnectionConfig {
	return m.client.Connection.Clone()
}

// Decide evaluates a self-contained request once without retries or history.
// Requests are read-only and must not be mutated during a call. Mutable response
// fields belong to the caller and are never reused by the model.
func (m *DecisionModel) Decide(ctx context.Context, req DecisionRequest) (DecisionResponse, error) {
	if ctx == nil {
		return DecisionResponse{}, fmt.Errorf("typesafe: context is required")
	}
	if err := ctx.Err(); err != nil {
		return DecisionResponse{}, err
	}
	if err := req.validate(m.images); err != nil {
		return DecisionResponse{}, fmt.Errorf("typesafe: %w", err)
	}
	fields := map[string]any{"model": m.name, "state": req.State, "questions": req.Questions}
	if len(req.Assets) > 0 {
		fields["assets"] = req.Assets
	}
	body, err := m.client.Post(ctx, "systemone", fields, m.options)
	if err != nil {
		return DecisionResponse{}, err
	}
	var response DecisionResponse
	if err := json.Unmarshal(body, &response); err != nil {
		return DecisionResponse{}, fmt.Errorf("typesafe: decode decision: %w", err)
	}
	if response.Model == "" || response.Answers == nil || response.Usage == nil {
		return DecisionResponse{}, fmt.Errorf("typesafe: incomplete decision response")
	}
	var native struct {
		Usage   map[string]json.RawMessage `json:"usage"`
		Answers map[string]json.RawMessage `json:"answers"`
	}
	if err := json.Unmarshal(body, &native); err != nil {
		return DecisionResponse{}, fmt.Errorf("typesafe: decode decision: %w", err)
	}
	for _, key := range []string{"input_tokens", "output_tokens"} {
		var value *int64
		if json.Unmarshal(native.Usage[key], &value) != nil || value == nil || *value < 0 {
			return DecisionResponse{}, fmt.Errorf("typesafe: missing or invalid usage %q", key)
		}
	}
	for name, q := range req.Questions {
		answer, ok := response.Answers[name]
		if !ok || answer.Type != q.Type {
			return DecisionResponse{}, fmt.Errorf("typesafe: missing or mismatched answer %q", name)
		}
		if answer.Type == "box" {
			var shape struct {
				Box        map[string]*float64 `json:"box"`
				Confidence json.RawMessage     `json:"confidence"`
			}
			if json.Unmarshal(native.Answers[name], &shape) != nil {
				return DecisionResponse{}, fmt.Errorf("typesafe: invalid box answer %q", name)
			}
			if len(shape.Confidence) == 0 {
				return DecisionResponse{}, fmt.Errorf("typesafe: missing box confidence")
			}
			for _, key := range []string{"top", "bottom", "left", "right"} {
				value := shape.Box[key]
				if value == nil || *value < 0 || *value > 1 {
					return DecisionResponse{}, fmt.Errorf("typesafe: missing or invalid box coordinate %q", key)
				}
			}
		}
		if err := answer.validate(); err != nil {
			return DecisionResponse{}, fmt.Errorf("typesafe: answer %q: %w", name, err)
		}
	}
	response.Raw = body
	return response, nil
}
