package model

import (
	"encoding/json"
	"slices"
)

// Replay retains provider-scoped ordered native JSON, including opaque reasoning.
// It is excluded from ordinary conversation JSON.
type Replay struct {
	provider, model, endpoint string
	blocks                    List[JSON]
}

// NewReplay freezes the order of already immutable native blocks.
func NewReplay(provider, model, endpoint string, blocks []JSON) Replay {
	return Replay{provider, model, endpoint, NewList(blocks)}
}

// Provider identifies the adapter that can interpret the native replay blocks.
func (r Replay) Provider() string { return r.provider }

// Model is the model identifier captured with the native response.
func (r Replay) Model() string { return r.model }

// Endpoint identifies the provider endpoint scoped to this replay.
func (r Replay) Endpoint() string { return r.endpoint }

// Blocks returns the native JSON blocks in provider order.
func (r Replay) Blocks() List[JSON] { return r.blocks }

// Empty reports whether the replay scope lacks a provider.
func (r Replay) Empty() bool { return r.provider == "" }

// Equal compares the replay scope and the exact ordered block bytes.
func (r Replay) Equal(other Replay) bool {
	return r.provider == other.provider && r.model == other.model && r.endpoint == other.endpoint && slices.Equal(r.blocks.values, other.blocks.values)
}

// MessageInput constructs a message from editable fields and immutable children.
type MessageInput struct {
	Role        Role          `json:"role"`
	Reasoning   []string      `json:"reasoning,omitempty"`
	Text        string        `json:"text,omitempty"`
	Content     []ContentPart `json:"content,omitempty"`
	ToolCalls   []ToolCall    `json:"tool_calls,omitempty"`
	ToolResults []ToolResult  `json:"tool_results,omitempty"`
	Replay      Replay        `json:"-"`
	// BackgroundResults retain completed outcomes without declaring native tool responses.
	BackgroundResults []ToolResult `json:"background_results,omitempty"`
}

// Message is an immutable conversation payload.
type Message struct{ data *messageData }
type messageData struct {
	role       Role
	reasoning  List[string]
	text       PreparedText
	calls      List[ToolCall]
	results    List[ToolResult]
	replay     Replay
	background List[ToolResult]
	content    []ContentPart
}

// NewMessage freezes editable sequence order, prepares text, and shares immutable children.
func NewMessage(in MessageInput) Message {
	text := in.Text
	if in.Content != nil {
		text = ContentText(in.Content)
	}
	return Message{&messageData{role: in.Role, reasoning: NewList(in.Reasoning), text: NewPreparedText(text), calls: NewList(in.ToolCalls), results: NewList(in.ToolResults), replay: in.Replay, background: NewList(in.BackgroundResults), content: slices.Clone(in.Content)}}
}

// Role identifies the message author. A zero Message has an empty role.
func (m Message) Role() Role {
	if m.data == nil {
		return ""
	}
	return m.data.role
}

// Text returns original text, decoding escaped canonical storage on demand.
func (m Message) Text() string {
	if m.data == nil {
		return ""
	}
	return m.data.text.String()
}

// PreparedText returns the reusable immutable JSON text without decoding it.
func (m Message) PreparedText() PreparedText {
	if m.data == nil {
		return PreparedText{}
	}
	return m.data.text
}

// WithToolCalls replaces call order while sharing unchanged immutable payloads.
func (m Message) WithToolCalls(calls []ToolCall) Message {
	d := m.copyData()
	d.calls = NewList(calls)
	return Message{d}
}

// WithToolResults replaces result order while sharing unchanged immutable payloads.
func (m Message) WithToolResults(results []ToolResult) Message {
	d := m.copyData()
	d.results = NewList(results)
	return Message{d}
}

// WithReplay replaces native replay while sharing unchanged immutable payloads.
func (m Message) WithReplay(replay Replay) Message {
	d := m.copyData()
	d.replay = replay
	return Message{d}
}

// WithoutReasoning removes readable reasoning while sharing other payloads.
func (m Message) WithoutReasoning() Message {
	d := m.copyData()
	d.reasoning = List[string]{}
	return Message{d}
}
func (m Message) copyData() *messageData {
	d := messageData{}
	if m.data != nil {
		d = *m.data
	}
	return &d
}

// Reasoning contains readable summaries. Native continuation data is in Replay.
func (m Message) Reasoning() List[string] {
	if m.data == nil {
		return List[string]{}
	}
	return m.data.reasoning
}

// ToolCalls returns the model's invocation order.
func (m Message) ToolCalls() List[ToolCall] {
	if m.data == nil {
		return List[ToolCall]{}
	}
	return m.data.calls
}

// ToolResults returns responses to model tool calls. Retained background results live in BackgroundResults.
func (m Message) ToolResults() List[ToolResult] {
	if m.data == nil {
		return List[ToolResult]{}
	}
	return m.data.results
}

// Replay carries opaque native response data used when continuing the conversation.
func (m Message) Replay() Replay {
	if m.data == nil {
		return Replay{}
	}
	return m.data.replay
}

// BackgroundResults returns retained outcomes excluded from native provider messages.
func (m Message) BackgroundResults() List[ToolResult] {
	if m.data == nil {
		return List[ToolResult]{}
	}
	return m.data.background
}

// Input creates an editable construction value. Escaped text is decoded on demand.
func (m Message) Input() MessageInput {
	return MessageInput{Role: m.Role(), Reasoning: slices.Clone(m.Reasoning().values), Text: m.Text(), Content: m.Content(), ToolCalls: slices.Clone(m.ToolCalls().values), ToolResults: slices.Clone(m.ToolResults().values), Replay: m.Replay(), BackgroundResults: slices.Clone(m.BackgroundResults().values)}
}

// Equal compares complete messages, including native replay.
func (m Message) Equal(n Message) bool {
	if m.data == n.data {
		return true
	}
	return slices.Equal(m.Content(), n.Content()) && m.Role() == n.Role() && m.PreparedText().Equal(n.PreparedText()) && slices.Equal(m.Reasoning().values, n.Reasoning().values) && slices.Equal(m.ToolCalls().values, n.ToolCalls().values) && slices.EqualFunc(m.ToolResults().values, n.ToolResults().values, ToolResult.Equal) && slices.EqualFunc(m.BackgroundResults().values, n.BackgroundResults().values, ToolResult.Equal) && m.Replay().Equal(n.Replay())
}

// MarshalJSON encodes this value without exposing its storage.
func (m Message) MarshalJSON() ([]byte, error) {
	in := m.Input()
	if in.Content != nil {
		in.Text = ""
	}
	return json.Marshal(in)
}

// UnmarshalJSON replaces this value with a newly frozen message.
func (m *Message) UnmarshalJSON(raw []byte) error {
	var input MessageInput
	if err := json.Unmarshal(raw, &input); err != nil {
		return err
	}
	*m = NewMessage(input)
	return nil
}

// Content returns owned ordered parts, sharing immutable images. Nil denotes legacy text.
func (m Message) Content() []ContentPart {
	return slices.Clone(m.contentParts())
}

func (m Message) contentParts() []ContentPart {
	if m.data == nil {
		return nil
	}
	return m.data.content
}
