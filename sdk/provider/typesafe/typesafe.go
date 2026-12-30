// Package typesafe adapts TypeSafe's stateless System One decision API.
package typesafe

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/internal/wire"
)

const (
	providerID      = "typesafe"
	officialBaseURL = "https://api.typesafe.ai/v1"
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
	cfg.Connection = cfg.Connection.Clone()
	if err := cfg.Connection.Validate(); err != nil {
		return nil, err
	}
	baseURL, err := wire.ClientBaseURL(cfg.Connection, cfg.BaseURL)
	if err != nil {
		return nil, fmt.Errorf("typesafe: %w", err)
	}
	if baseURL == "" {
		baseURL = officialBaseURL
	}
	cfg.BaseURL = baseURL
	return &Client{config: cfg}, nil
}

// ProviderID identifies the native protocol without I/O.
func (*Client) ProviderID() string { return providerID }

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
	client  wire.HTTP
	options map[string]json.RawMessage
}

// SelectDecisionModel validates and snapshots settings without I/O.
func (c *Client) SelectDecisionModel(cfg DecisionModelConfig) (*DecisionModel, error) {
	if strings.TrimSpace(cfg.Model) == "" {
		return nil, fmt.Errorf("typesafe: model ID is required")
	}
	options, err := wire.Options(struct{}{}, cfg.Options.ExtraBody, "model", "state", "questions", "assets")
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
	return &DecisionModel{name: cfg.Model, images: cfg.Options.Images, options: options, client: wire.HTTP{BaseURL: c.config.BaseURL, Client: c.config.HTTPClient, Connection: c.config.Connection, Provider: providerID, Headers: headers, ErrorMessage: errorDetail}}, nil
}

// errorDetail reads System One's top-level detail, which is text or structured JSON.
func errorDetail(body []byte) string {
	detail := wire.DecodeObject(body)["detail"]
	if message := wire.String(detail); message != "" {
		return message
	}
	if len(detail) > 0 && !bytes.Equal(detail, []byte("null")) {
		return string(detail)
	}
	return ""
}

// ModelID returns the configured model identifier without I/O.
func (m *DecisionModel) ModelID() string { return m.name }

// ProviderID identifies the native protocol without I/O.
func (*DecisionModel) ProviderID() string { return providerID }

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

// DecisionRequest contains native shared state, named questions, and image assets.
// Content accepts JSON strings, objects, or arrays, preserving native numbers.
type DecisionRequest struct {
	State     json.RawMessage             `json:"state"`
	Questions map[string]DecisionQuestion `json:"questions"`
	Assets    map[string]DecisionAsset    `json:"assets,omitempty"`
}

// DecisionQuestion is a native tagged question. Type is noul, choice, score, or
// box. Instructions and criteria accept structured native JSON content. Choice
// criteria is an object; Score criteria is an ordered array; Noul criteria is an
// optional object keyed by true and false. Box has no criteria.
type DecisionQuestion struct {
	Type         string          `json:"type"`
	Instructions json.RawMessage `json:"instructions,omitempty"`
	Criteria     json.RawMessage `json:"criteria,omitempty"`
}

// DecisionAsset is a PNG or JPEG image encoded in a JSON request. Multipart
// uploads are not supported. Asset keys are referenced in native content.
type DecisionAsset struct {
	Type       string `json:"type"`
	Format     string `json:"format"`
	DataBase64 string `json:"data_base64"`
}

// DecisionResponse retains native answers and usage. Raw owns the complete wire
// response independently of the decoded fields, including unknown native fields.
type DecisionResponse struct {
	Model   string                    `json:"model"`
	Answers map[string]DecisionAnswer `json:"answers"`
	Usage   *DecisionUsage            `json:"usage"`
	Raw     json.RawMessage           `json:"-"`
}

// DecisionAnswer retains native fields for the variant identified by Type.
// Optional pointers distinguish absent values from explicit zero. Score is a
// weighted value and may fall between levels; Legend retains native level labels.
type DecisionAnswer struct {
	Type          string                     `json:"type"`
	Noul          *float64                   `json:"noul,omitempty"`
	Choice        *string                    `json:"choice,omitempty"`
	Score         *float64                   `json:"score,omitempty"`
	Box           *DecisionBox               `json:"box,omitempty"`
	Confidence    *float64                   `json:"confidence,omitempty"`
	Probabilities map[string]float64         `json:"probabilities,omitempty"`
	Legend        map[string]json.RawMessage `json:"legend,omitempty"`
}

// DecisionBox contains normalized image coordinates returned by a Box question.
type DecisionBox struct {
	Top    float64 `json:"top"`
	Bottom float64 `json:"bottom"`
	Left   float64 `json:"left"`
	Right  float64 `json:"right"`
}

// DecisionUsage preserves native counters without synthesizing totals.
type DecisionUsage struct {
	InputTokens  int64 `json:"input_tokens"`
	OutputTokens int64 `json:"output_tokens"`
}

func content(raw json.RawMessage) bool {
	raw = bytes.TrimSpace(raw)
	return len(raw) > 0 && json.Valid(raw) && (raw[0] == '"' || raw[0] == '{' || raw[0] == '[')
}
func optionalContent(raw json.RawMessage) bool {
	return len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) || content(raw)
}

func (r DecisionRequest) validate(images bool) error {
	if !content(r.State) {
		return fmt.Errorf("state must be a JSON string, object, or array")
	}
	if len(r.Questions) == 0 {
		return fmt.Errorf("questions are required")
	}
	for name, q := range r.Questions {
		if !optionalContent(q.Instructions) {
			return fmt.Errorf("question %q requires instructions as a JSON string, object, or array", name)
		}
		switch q.Type {
		case "noul":
			if len(q.Criteria) > 0 && !bytes.Equal(bytes.TrimSpace(q.Criteria), []byte("null")) {
				var criteria map[string]json.RawMessage
				if json.Unmarshal(q.Criteria, &criteria) != nil || criteria == nil {
					return fmt.Errorf("question %q requires object criteria", name)
				}
				for key, value := range criteria {
					if (key != "true" && key != "false") || !optionalContent(value) {
						return fmt.Errorf("question %q has invalid noul criteria", name)
					}
				}
			}
		case "choice":
			var criteria map[string]json.RawMessage
			if json.Unmarshal(q.Criteria, &criteria) != nil || len(criteria) == 0 {
				return fmt.Errorf("question %q requires choice criteria", name)
			}
			for _, value := range criteria {
				if !optionalContent(value) {
					return fmt.Errorf("question %q has invalid choice criteria", name)
				}
			}
		case "score":
			var criteria []json.RawMessage
			if json.Unmarshal(q.Criteria, &criteria) != nil || len(criteria) < 1 || len(criteria) > 10 {
				return fmt.Errorf("question %q requires 1–10 score levels", name)
			}
			for _, value := range criteria {
				if !content(value) {
					return fmt.Errorf("question %q has invalid score level", name)
				}
			}
		case "box":
			if !images || len(r.Assets) == 0 {
				return fmt.Errorf("box questions require Images and image assets")
			}
			if len(q.Criteria) > 0 && !bytes.Equal(bytes.TrimSpace(q.Criteria), []byte("null")) {
				return fmt.Errorf("box questions cannot have criteria")
			}
		default:
			return fmt.Errorf("unsupported question type %q", q.Type)
		}
	}
	if len(r.Assets) > 0 && !images {
		return fmt.Errorf("image assets require Images")
	}
	for name, asset := range r.Assets {
		if name == "" || asset.Type != "image" || (asset.Format != "png" && asset.Format != "jpeg" && asset.Format != "jpg") || asset.DataBase64 == "" {
			return fmt.Errorf("invalid image asset %q", name)
		}
		if _, err := base64.StdEncoding.DecodeString(asset.DataBase64); err != nil {
			return fmt.Errorf("image asset %q has invalid base64", name)
		}
	}
	return nil
}

func (a DecisionAnswer) validate() error {
	switch a.Type {
	case "noul":
		if a.Noul == nil {
			return fmt.Errorf("missing noul")
		}
	case "choice":
		if a.Choice == nil || a.Probabilities == nil || a.Confidence == nil {
			return fmt.Errorf("incomplete choice")
		}
	case "score":
		if a.Score == nil || a.Probabilities == nil || a.Confidence == nil || a.Legend == nil {
			return fmt.Errorf("incomplete score")
		}
	case "box":
		if a.Box == nil {
			return fmt.Errorf("incomplete box")
		}
	}
	return nil
}
