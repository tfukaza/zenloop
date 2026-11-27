---
layout: ../../../../../layouts/Docs.astro
title: "sdk/provider/typesafe API"
---

# sdk/provider/typesafe API


Import `github.com/tfukaza/zenloop/sdk/provider/typesafe`. This reference includes all exported declarations and their source comments.

[Source](https://github.com/tfukaza/zenloop/tree/main/sdk/provider/typesafe)

```go
package typesafe // import "github.com/tfukaza/zenloop/sdk/provider/typesafe"

Package typesafe adapts TypeSafe's stateless System One decision API.

TYPES

type Client struct {
	// Has unexported fields.
}
    Client holds immutable connection settings and permits concurrent selection.
    HTTP clients and authentication callback captures remain application-owned.

func NewClient(cfg ClientConfig) (*Client, error)
    NewClient snapshots settings without resolving credentials or performing
    I/O.

func (c *Client) ConnectionConfig() provider.ConnectionConfig
    ConnectionConfig returns an owned configuration snapshot.

func (*Client) ProviderID() string
    ProviderID identifies the native protocol without I/O.

func (c *Client) SelectDecisionModel(cfg DecisionModelConfig) (*DecisionModel, error)
    SelectDecisionModel validates and snapshots settings without I/O.

type ClientConfig struct {
	BaseURL    string
	HTTPClient *http.Client
	Connection provider.ConnectionConfig
}
    ClientConfig configures reusable transport and authentication.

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
    DecisionAnswer retains native fields for the variant identified by Type.
    Optional pointers distinguish absent values from explicit zero. Score is
    a weighted value and may fall between levels; Legend retains native level
    labels.

type DecisionAsset struct {
	Type       string `json:"type"`
	Format     string `json:"format"`
	DataBase64 string `json:"data_base64"`
}
    DecisionAsset is a PNG or JPEG image encoded in a JSON request. Multipart
    uploads are not supported. Asset keys are referenced in native content.

type DecisionBox struct {
	Top    float64 `json:"top"`
	Bottom float64 `json:"bottom"`
	Left   float64 `json:"left"`
	Right  float64 `json:"right"`
}
    DecisionBox contains normalized image coordinates returned by a Box
    question.

type DecisionModel struct {
	// Has unexported fields.
}
    DecisionModel is immutable and supports concurrent stateless calls.

func (m *DecisionModel) ConnectionConfig() provider.ConnectionConfig
    ConnectionConfig returns an owned configuration snapshot.

func (m *DecisionModel) Decide(ctx context.Context, req DecisionRequest) (DecisionResponse, error)
    Decide evaluates a self-contained request once without retries or history.
    Requests are read-only and must not be mutated during a call. Mutable
    response fields belong to the caller and are never reused by the model.

func (m *DecisionModel) ModelID() string
    ModelID returns the configured model identifier without I/O.

func (*DecisionModel) ProviderID() string
    ProviderID identifies the native protocol without I/O.

type DecisionModelConfig struct {
	Model   string
	Options DecisionOptions
}
    DecisionModelConfig selects an explicit model and provider-native options.

type DecisionOptions struct {
	Images      bool                       `json:"-"`
	LongContext bool                       `json:"-"`
	ExtraBody   map[string]json.RawMessage `json:"-"`
}
    DecisionOptions configures System One features. Experimental features
    are off by default. ExtraBody cannot override model, state, questions,
    or assets.

type DecisionQuestion struct {
	Type         string          `json:"type"`
	Instructions json.RawMessage `json:"instructions,omitempty"`
	Criteria     json.RawMessage `json:"criteria,omitempty"`
}
    DecisionQuestion is a native tagged question. Type is noul, choice, score,
    or box. Instructions and criteria accept structured native JSON content.
    Choice criteria is an object; Score criteria is an ordered array; Noul
    criteria is an optional object keyed by true and false. Box has no criteria.

type DecisionRequest struct {
	State     json.RawMessage             `json:"state"`
	Questions map[string]DecisionQuestion `json:"questions"`
	Assets    map[string]DecisionAsset    `json:"assets,omitempty"`
}
    DecisionRequest contains native shared state, named questions, and image
    assets. Content accepts JSON strings, objects, or arrays, preserving native
    numbers.

type DecisionResponse struct {
	Model   string                    `json:"model"`
	Answers map[string]DecisionAnswer `json:"answers"`
	Usage   *DecisionUsage            `json:"usage"`
	Raw     json.RawMessage           `json:"-"`
}
    DecisionResponse retains native answers and usage. Raw owns the complete
    wire response independently of the decoded fields, including unknown native
    fields.

type DecisionUsage struct {
	InputTokens  int64 `json:"input_tokens"`
	OutputTokens int64 `json:"output_tokens"`
}
    DecisionUsage preserves native counters without synthesizing totals.
```
