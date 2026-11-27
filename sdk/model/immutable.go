package model

import (
	"encoding/json"
	"io"
	"iter"
	"slices"
)

// List is a frozen sequence of immutable values. Its zero value is empty.
type List[T any] struct{ values []T }

func list[T any](values []T) List[T] { return List[T]{slices.Clone(values)} }

// Len returns the number of values.
func (l List[T]) Len() int { return len(l.values) }

// At returns a value at an index, with the same bounds rules as a slice.
func (l List[T]) At(i int) T { return l.values[i] }

// All iterates the sequence in order.
func (l List[T]) All() iter.Seq2[int, T] {
	return func(yield func(int, T) bool) {
		for i, v := range l.values {
			if !yield(i, v) {
				return
			}
		}
	}
}

// JSON retains exact JSON bytes as immutable text. Zero means an absent value.
// Construction retains invalid syntax; consumers decide whether to reject it.
type JSON struct {
	text    string
	present bool
	valid   bool
}

// NewJSON freezes raw bytes, distinguishing a nil value from present empty data.
func NewJSON(raw []byte) JSON {
	if raw == nil {
		return JSON{}
	}
	return JSON{text: string(raw), present: true, valid: json.Valid(raw)}
}

// Len returns the raw byte length.
func (v JSON) Len() int { return len(v.text) }

// String returns the exact raw JSON text.
func (v JSON) String() string { return v.text }

// Equal compares exact presence and bytes.
func (v JSON) Equal(other JSON) bool { return v == other }

// Decode decodes the retained JSON without exposing its storage.
func (v JSON) Decode(dst any) error { return json.Unmarshal([]byte(v.text), dst) }

// WriteTo writes raw JSON to a writer.
func (v JSON) WriteTo(w io.Writer) (int64, error) {
	n, e := io.WriteString(w, v.text)
	return int64(n), e
}

// MarshalJSON returns independently owned encoding bytes.
func (v JSON) MarshalJSON() ([]byte, error) {
	if !v.present {
		return []byte("null"), nil
	}
	return []byte(v.text), nil
}
func (v JSON) input() json.RawMessage {
	if !v.present {
		return nil
	}
	return json.RawMessage(v.text)
}

// Replay retains provider-scoped ordered native JSON, including opaque reasoning.
// It is excluded from ordinary conversation JSON.
type Replay struct {
	provider, model, endpoint string
	blocks                    List[JSON]
}

// NewReplay freezes the order of already immutable native blocks.
func NewReplay(provider, model, endpoint string, blocks []JSON) Replay {
	return Replay{provider, model, endpoint, list(blocks)}
}

// Provider returns immutable provider.
func (r Replay) Provider() string { return r.provider }

// Model returns immutable model.
func (r Replay) Model() string { return r.model }

// Endpoint returns immutable endpoint.
func (r Replay) Endpoint() string { return r.endpoint }

// Blocks returns immutable blocks.
func (r Replay) Blocks() List[JSON] { return r.blocks }

// Empty returns immutable empty.
func (r Replay) Empty() bool { return r.provider == "" }

// Equal returns immutable equal.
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
	return Message{&messageData{role: in.Role, reasoning: list(in.Reasoning), text: NewPreparedText(text), calls: list(in.ToolCalls), results: list(in.ToolResults), replay: in.Replay, background: list(in.BackgroundResults), content: slices.Clone(in.Content)}}
}

// Role returns immutable role.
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
	d.calls = list(calls)
	return Message{d}
}

// WithToolResults replaces result order while sharing unchanged immutable payloads.
func (m Message) WithToolResults(results []ToolResult) Message {
	d := m.copyData()
	d.results = list(results)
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

// Reasoning returns immutable reasoning.
func (m Message) Reasoning() List[string] {
	if m.data == nil {
		return List[string]{}
	}
	return m.data.reasoning
}

// ToolCalls returns immutable tool calls.
func (m Message) ToolCalls() List[ToolCall] {
	if m.data == nil {
		return List[ToolCall]{}
	}
	return m.data.calls
}

// ToolResults returns immutable tool results.
func (m Message) ToolResults() List[ToolResult] {
	if m.data == nil {
		return List[ToolResult]{}
	}
	return m.data.results
}

// Replay returns immutable replay.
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

// RequestInput constructs a request with editable order and immutable values.
type RequestInput struct {
	SystemPrompt string
	// Messages contains retained conversation; RequestOnlyMessages follows it on the wire.
	Messages []Message
	Tools    []ToolDefinition
	// RequestOnlyMessages is a temporary suffix included in this request, not retained history.
	RequestOnlyMessages []Message
}

// Request is immutable system guidance, conversation, and tool definitions.
type Request struct {
	systemPrompt     PreparedText
	messages         List[Message]
	tools            List[ToolDefinition]
	requestOnlyCount int
}

// NewRequest prepares system text and freezes order without duplicating message payloads.
func NewRequest(in RequestInput) Request {
	var messages List[Message]
	if len(in.RequestOnlyMessages) > 0 {
		all := make([]Message, len(in.Messages)+len(in.RequestOnlyMessages))
		copy(all, in.Messages)
		copy(all[len(in.Messages):], in.RequestOnlyMessages)
		messages = List[Message]{all}
	} else {
		messages = list(in.Messages)
	}
	return Request{
		systemPrompt: NewPreparedText(in.SystemPrompt), messages: messages,
		tools: list(in.Tools), requestOnlyCount: len(in.RequestOnlyMessages),
	}
}

// SystemPrompt returns immutable system prompt.
func (r Request) SystemPrompt() string { return r.systemPrompt.String() }

// PreparedSystemPrompt returns reusable immutable system text without decoding.
func (r Request) PreparedSystemPrompt() PreparedText { return r.systemPrompt }

// Messages returns the complete immutable sequence, including the request-only suffix.
func (r Request) Messages() List[Message] { return r.messages }

// RequestOnlyMessages returns the immutable temporary suffix of Messages.
func (r Request) RequestOnlyMessages() List[Message] {
	return r.messages.Slice(r.messages.Len()-r.requestOnlyCount, r.messages.Len())
}

// Tools returns immutable tools.
func (r Request) Tools() List[ToolDefinition] { return r.tools }

// Input returns independent editable order slices, separating retained messages
// from the request-only suffix, and decodes system text on demand.
func (r Request) Input() RequestInput {
	boundary := r.messages.Len() - r.requestOnlyCount
	return RequestInput{
		SystemPrompt: r.SystemPrompt(), Messages: slices.Clone(r.messages.values[:boundary]),
		Tools: slices.Clone(r.tools.values), RequestOnlyMessages: slices.Clone(r.messages.values[boundary:]),
	}
}

// Equal compares complete requests.
func (r Request) Equal(other Request) bool {
	if !r.systemPrompt.Equal(other.systemPrompt) || r.messages.Len() != other.messages.Len() || r.requestOnlyCount != other.requestOnlyCount || !slices.Equal(r.tools.values, other.tools.values) {
		return false
	}
	for i, m := range r.messages.All() {
		if !m.Equal(other.messages.At(i)) {
			return false
		}
	}
	return true
}

// NewList freezes sequence order. Elements must themselves be immutable.
func NewList[T any](values []T) List[T] { return list(values) }

// Present distinguishes an absent JSON value from present empty data.
func (v JSON) Present() bool { return v.present }

// Slice returns a read-only subsequence using slice bounds rules.
func (l List[T]) Slice(start, end int) List[T] { return List[T]{l.values[start:end]} }

// MarshalJSON encodes the immutable sequence without exposing its storage.
func (l List[T]) MarshalJSON() ([]byte, error) { return json.Marshal(l.values) }

// UnmarshalJSON replaces this value with a newly frozen message.
func (m *Message) UnmarshalJSON(raw []byte) error {
	var input MessageInput
	if err := json.Unmarshal(raw, &input); err != nil {
		return err
	}
	*m = NewMessage(input)
	return nil
}

// UnmarshalJSON replaces this value with owned immutable JSON.
func (v *JSON) UnmarshalJSON(raw []byte) error { *v = NewJSON(raw); return nil }

// Valid reports whether this value can be written as JSON; absent values encode as null.
func (v JSON) Valid() bool { return !v.present || v.valid }

// Content returns owned ordered parts, sharing immutable images. Nil denotes legacy text.
func (m Message) Content() []ContentPart {
	if m.data == nil {
		return nil
	}
	return slices.Clone(m.contentParts())
}

func (m Message) contentParts() []ContentPart {
	if m.data == nil {
		return nil
	}
	return m.data.content
}
