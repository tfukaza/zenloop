package model

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/tfukaza/zenloop/sdk/work"
)

// ToolDefinitionInput constructs a definition from mutable schema objects.
type ToolDefinitionInput struct {
	Name         string
	Description  string
	Parameters   map[string]any
	OutputSchema map[string]any
}

// ToolDefinition contains immutable tool guidance and schemas.
type ToolDefinition struct {
	name, description        string
	parameters, outputSchema JSON
}

// NewToolDefinition freezes both schemas, rejecting values JSON cannot represent.
func NewToolDefinition(in ToolDefinitionInput) (ToolDefinition, error) {
	p, e := json.Marshal(in.Parameters)
	if e != nil {
		return ToolDefinition{}, e
	}
	o, e := json.Marshal(in.OutputSchema)
	if e != nil {
		return ToolDefinition{}, e
	}
	return ToolDefinition{in.Name, in.Description, NewJSON(p), NewJSON(o)}, nil
}

// Name returns immutable name.
func (d ToolDefinition) Name() string { return d.name }

// Description returns immutable description.
func (d ToolDefinition) Description() string { return d.description }

// Parameters returns immutable parameters.
func (d ToolDefinition) Parameters() JSON { return d.parameters }

// OutputSchema returns immutable output schema.
func (d ToolDefinition) OutputSchema() JSON { return d.outputSchema }

// Input decodes independently owned editable schemas.
func (d ToolDefinition) Input() ToolDefinitionInput {
	in := ToolDefinitionInput{Name: d.name, Description: d.description}
	parameterDecoder := json.NewDecoder(strings.NewReader(d.parameters.String()))
	parameterDecoder.UseNumber()
	_ = parameterDecoder.Decode(&in.Parameters)
	outputDecoder := json.NewDecoder(strings.NewReader(d.outputSchema.String()))
	outputDecoder.UseNumber()
	_ = outputDecoder.Decode(&in.OutputSchema)
	return in
}

// MarshalJSON encodes this value without exposing its storage.
func (d ToolDefinition) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Name         string `json:"name"`
		Description  string `json:"description"`
		Parameters   JSON   `json:"parameters"`
		OutputSchema JSON   `json:"output_schema"`
	}{d.name, d.description, d.parameters, d.outputSchema})
}

// ToolCallInput constructs a call from editable argument bytes.
type ToolCallInput struct {
	ID         string
	ProviderID string
	Name       string
	Arguments  json.RawMessage
}

// ToolCall is an immutable invocation including provider correlation.
type ToolCall struct {
	id, providerID, name string
	arguments            JSON
}

// NewToolCall freezes invocation arguments and identity.
func NewToolCall(in ToolCallInput) ToolCall {
	return ToolCall{in.ID, in.ProviderID, in.Name, NewJSON(in.Arguments)}
}

// ID returns immutable i d.
func (c ToolCall) ID() string { return c.id }

// ProviderID returns immutable provider i d.
func (c ToolCall) ProviderID() string { return c.providerID }

// Name returns immutable name.
func (c ToolCall) Name() string { return c.name }

// Arguments returns immutable arguments.
func (c ToolCall) Arguments() JSON { return c.arguments }

// Input returns an independently editable construction value.
func (c ToolCall) Input() ToolCallInput {
	return ToolCallInput{c.id, c.providerID, c.name, c.arguments.input()}
}

// MarshalJSON encodes this value without exposing its storage.
func (c ToolCall) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		ID        string `json:"id"`
		Name      string `json:"name"`
		Arguments JSON   `json:"arguments"`
	}{c.id, c.name, c.arguments})
}

// ToolError describes a tool failure. Returned values contain no shared state.
type ToolError struct {
	Message string `json:"message"`
}

// ToolResultInput constructs a result from independently editable fields.
type ToolResultInput struct {
	CallID     string
	ProviderID string
	Name       string
	Data       json.RawMessage
	Content    []ContentPart
	Error      *ToolError
	Work       *work.Info
}

// ToolResult contains immutable validated data and execution metadata.
type ToolResult struct {
	callID, providerID, name string
	data                     JSON
	dataLen                  int
	content                  *frozenContent
	hasContent               bool
	envelope                 PreparedText
	failure                  ToolError
	failed                   bool
	work                     work.Info
	hasWork                  bool
}

// NewToolResult freezes result bytes and execution metadata.
func NewToolResult(in ToolResultInput) ToolResult {
	r := ToolResult{callID: in.CallID, providerID: in.ProviderID, name: in.Name, data: NewJSON(in.Data), dataLen: len(in.Data)}
	if in.Content != nil {
		r.content = &frozenContent{parts: slices.Clone(in.Content)}
		r.hasContent = true
	}
	if in.Error != nil {
		r.failure = *in.Error
		r.failed = true
	}
	if in.Work != nil {
		r.work = *in.Work
		r.hasWork = true
	}
	encoded, err := json.Marshal(in.Data)
	if !r.hasContent && err == nil && in.Data != nil && utf8.Valid(in.Data) && bytes.Equal(encoded, in.Data) {
		r.envelope = NewPreparedText(r.encodeEnvelope())
		r.data = JSON{}
	}
	return r
}

// CallID returns immutable call i d.
func (r ToolResult) CallID() string { return r.callID }

// ProviderID returns immutable provider i d.
func (r ToolResult) ProviderID() string { return r.providerID }

// Name returns immutable name.
func (r ToolResult) Name() string { return r.name }

// DataLen returns the original input JSON byte length without decoding its storage.
func (r ToolResult) DataLen() int { return r.dataLen }

// Data returns exact immutable input JSON. Canonical prepared results decode on demand.
func (r ToolResult) Data() JSON {
	if r.envelope.Empty() {
		return r.data
	}
	var envelope struct {
		Data json.RawMessage `json:"data"`
	}
	_ = json.Unmarshal([]byte(r.envelope.String()), &envelope)
	return NewJSON(envelope.Data)
}

// Equal compares result values, including transport correlation and execution metadata.
func (r ToolResult) Equal(other ToolResult) bool {
	if r.callID != other.callID || r.providerID != other.providerID || r.name != other.name || r.failure != other.failure || r.failed != other.failed || r.work != other.work || r.hasWork != other.hasWork || !slices.Equal(r.Content(), other.Content()) || r.hasContent != other.hasContent {
		return false
	}
	if !r.envelope.Empty() && !other.envelope.Empty() {
		return r.envelope.Equal(other.envelope)
	}
	return r.Data().Equal(other.Data())
}

// Content returns independently owned ordered parts; nil means JSON rendering.
func (r ToolResult) Content() []ContentPart {
	if !r.hasContent {
		return nil
	}
	return slices.Clone(r.contentParts())
}

// Error returns immutable error.
func (r ToolResult) Error() ToolError { return r.failure }

// HasError returns immutable has error.
func (r ToolResult) HasError() bool { return r.failed }

// Work returns immutable work.
func (r ToolResult) Work() work.Info { return r.work }

// HasWork returns immutable has work.
func (r ToolResult) HasWork() bool { return r.hasWork }

// Input returns an independently editable construction value.
func (r ToolResult) Input() ToolResultInput {
	in := ToolResultInput{CallID: r.callID, ProviderID: r.providerID, Name: r.name, Data: r.Data().input(), Content: r.Content()}
	if r.failed {
		v := r.failure
		in.Error = &v
	}
	if r.hasWork {
		v := r.work
		in.Work = &v
	}
	return in
}

// MarshalJSON encodes this value without exposing its storage.
func (r ToolResult) MarshalJSON() ([]byte, error) {
	failure, background := r.metadata()
	return json.Marshal(struct {
		CallID  string         `json:"call_id"`
		Name    string         `json:"name"`
		Data    JSON           `json:"data"`
		Content *[]ContentPart `json:"content,omitempty"`
		Error   *ToolError     `json:"error"`
		Work    *work.Info     `json:"work,omitempty"`
	}{r.callID, r.name, r.Data(), r.contentPointer(), failure, background})
}

// Envelope returns provider-visible data and status. Prepared results decode on demand.
func (r ToolResult) Envelope() string {
	if r.hasContent {
		return r.projectContent()
	}
	if !r.envelope.Empty() {
		return r.envelope.String()
	}
	return r.encodeEnvelope()
}

// PreparedEnvelope returns reusable JSON-string storage for the provider envelope.
// Noncanonical or invalid input retains exact raw data and is encoded on demand.
func (r ToolResult) PreparedEnvelope() PreparedText {
	if r.hasContent {
		return NewPreparedText(r.projectContent())
	}
	if !r.envelope.Empty() {
		return r.envelope
	}
	return NewPreparedText(r.encodeEnvelope())
}

func (r ToolResult) encodeEnvelope() string {
	failure, background := r.metadata()
	envelope := struct {
		CallID string     `json:"call_id,omitempty"`
		Data   JSON       `json:"data"`
		Error  *ToolError `json:"error"`
		Work   *work.Info `json:"work,omitempty"`
	}{r.callID, r.data, failure, background}
	var body strings.Builder
	body.Grow(r.data.Len() + 64)
	encoder := json.NewEncoder(&body)
	if err := encoder.Encode(envelope); err != nil {
		body.Reset()
		envelope.Data = JSON{}
		envelope.Error = &ToolError{Message: "invalid tool result"}
		envelope.Work = nil
		_ = encoder.Encode(envelope)
	}
	return strings.TrimSuffix(body.String(), "\n")
}

// WithIdentity returns a call with public and provider correlation changed.
func (c ToolCall) WithIdentity(id, providerID string) ToolCall {
	c.id, c.providerID = id, providerID
	return c
}

// WithCorrelation returns a result with request-only correlation changed.
func (r ToolResult) WithCorrelation(providerID, name string) ToolResult {
	r.providerID, r.name = providerID, name
	return r
}

// UnmarshalJSON replaces this call with a newly frozen construction value.
func (c *ToolCall) UnmarshalJSON(raw []byte) error {
	var in struct {
		ID        string          `json:"id"`
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return err
	}
	*c = NewToolCall(ToolCallInput{ID: in.ID, Name: in.Name, Arguments: in.Arguments})
	return nil
}

// UnmarshalJSON replaces this result with a newly frozen construction value.
func (r *ToolResult) UnmarshalJSON(raw []byte) error {
	var in struct {
		CallID  string          `json:"call_id"`
		Name    string          `json:"name"`
		Data    json.RawMessage `json:"data"`
		Content []ContentPart   `json:"content"`
		Error   *ToolError      `json:"error"`
		Work    *work.Info      `json:"work"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return err
	}
	*r = NewToolResult(ToolResultInput{CallID: in.CallID, Name: in.Name, Data: in.Data, Content: in.Content, Error: in.Error, Work: in.Work})
	return nil
}

func (r ToolResult) metadata() (*ToolError, *work.Info) {
	var failure *ToolError
	var background *work.Info
	if r.failed {
		v := r.failure
		failure = &v
	}
	if r.hasWork {
		v := r.work
		background = &v
	}
	return failure, background
}

// UnmarshalJSON replaces this definition with frozen, number-preserving schemas.
func (d *ToolDefinition) UnmarshalJSON(raw []byte) error {
	var fields struct {
		Name         string          `json:"name"`
		Description  string          `json:"description"`
		Parameters   json.RawMessage `json:"parameters"`
		OutputSchema json.RawMessage `json:"output_schema"`
	}
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	input := ToolDefinitionInput{Name: fields.Name, Description: fields.Description}
	for _, schema := range []struct {
		raw    json.RawMessage
		target *map[string]any
	}{{fields.Parameters, &input.Parameters}, {fields.OutputSchema, &input.OutputSchema}} {
		if len(schema.raw) == 0 {
			continue
		}
		decoder := json.NewDecoder(strings.NewReader(string(schema.raw)))
		decoder.UseNumber()
		if err := decoder.Decode(schema.target); err != nil {
			return err
		}
	}
	frozen, err := NewToolDefinition(input)
	if err != nil {
		return err
	}
	*d = frozen
	return nil
}

func (r ToolResult) contentPointer() *[]ContentPart {
	if !r.hasContent {
		return nil
	}
	v := r.Content()
	return &v
}
func (r ToolResult) projectContent() string {
	var out strings.Builder
	for i, p := range r.Content() {
		if i > 0 {
			out.WriteByte('\n')
		}
		out.WriteString(ContentText([]ContentPart{p}))
	}
	if r.failed || r.hasWork {
		failure, background := r.metadata()
		b, _ := json.Marshal(struct {
			CallID string     `json:"call_id"`
			Error  *ToolError `json:"error,omitempty"`
			Work   *work.Info `json:"work,omitempty"`
		}{r.callID, failure, background})
		out.WriteByte('\n')
		out.Write(b)
	}
	return out.String()
}

type frozenContent struct{ parts []ContentPart }

func (r ToolResult) contentParts() []ContentPart {
	if r.content == nil {
		return nil
	}
	return r.content.parts
}
