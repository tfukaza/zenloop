---
layout: ../../../../layouts/Docs.astro
title: "sdk/model API"
---

# sdk/model API


Import `github.com/tfukaza/zenloop/sdk/model`. This reference includes all exported declarations and their source comments.

[Source](https://github.com/tfukaza/zenloop/tree/main/sdk/model)

```go
package model // import "github.com/tfukaza/zenloop/sdk/model"

Package model defines the vendor-independent, non-streaming model boundary.

CONSTANTS

const MaxImageBytes = 20 << 20
    MaxImageBytes bounds an encoded image before decoding or retaining it.


VARIABLES

var ErrTokenCountingUnsupported = errors.New("input token counting is unsupported")
    ErrTokenCountingUnsupported means the model cannot count this request
    natively.


FUNCTIONS

func ContentText(parts []ContentPart) string
    ContentText is a safe readable projection that never includes encoded image
    bytes.


TYPES

type Client interface {
	ProviderID() string
	SelectModel(Config) (Model, error)
}
    Client selects immutable model settings to a reusable provider connection.
    Implementations must permit concurrent selection and generation without I/O
    at selection.

type ClientSet struct {
	// Has unexported fields.
}
    ClientSet is an immutable, case-sensitive registry of application-owned
    clients. A nil set behaves as an empty set. Clients remain shared; sessions
    do not close them.

func NewClientSet(clients map[string]Client) (*ClientSet, error)
    NewClientSet snapshots names and rejects blank names and nil clients.

func (s *ClientSet) All() map[string]Client
    All returns an owned map containing shared client references.

func (s *ClientSet) Owns(m Model) bool
    Owns reports whether a model was selected through this registry. It checks
    binding provenance, not an authorization or isolation boundary.

func (s *ClientSet) SelectModel(name string, config Config) (Model, error)
    SelectModel selects typed configuration without retrieving credentials or
    performing inference.

type Config interface{ ProviderID() string }
    Config supplies provider-specific model settings without authentication.

type ContentPart struct {
	Text  string `json:"text,omitempty"`
	Image Image  `json:"-"`
}
    ContentPart is an ordered text or image part. Image's zero value denotes
    text.

func (p ContentPart) MarshalJSON() ([]byte, error)

func (p *ContentPart) UnmarshalJSON(b []byte) error

type ContextResetter interface {
	ResetContext(context.Context, []Message) ([]Message, error)
}
    ContextResetter prepares retained messages for a new conversation prefix.
    Implementations clone mutable fields, remove invalidated native reasoning,
    preserve visible text/tool relationships, and reject unsupported resets.
    The caller must explicitly opt into this lossy operation; ordinary replay is
    unaffected.

type Identity struct{ Client, Provider, Model string }
    Identity describes a selected model without connection or credential data.

func IdentityOf(m Model) Identity
    IdentityOf returns selection provenance when available; unknown providers
    stay empty.

type Image struct {
	// Has unexported fields.
}
    Image is an immutable encoded static image. Copies share frozen encoded
    storage.

func NewImage(mime string, data []byte) (Image, error)
    NewImage validates encoded image bytes and freezes them. Empty mime detects
    the format.

func (i Image) Bytes() []byte
    Bytes returns an owned copy of the original encoded bytes.

func (i Image) Empty() bool
    Empty reports whether an image is absent.

func (i Image) Height() int
    Height returns the encoded image height.

func (i Image) Len() int
    Len returns the encoded byte count without copying.

func (i Image) MIMEType() string
    MIMEType returns the validated media type.

func (i Image) MarshalJSON() ([]byte, error)

func (i *Image) UnmarshalJSON(b []byte) error

func (i Image) Width() int
    Width returns the encoded image width.

type ImageInput interface{ ImageInputFormats() []string }
    ImageInput reports adapter-supported image input formats, without model-name
    inference.

type InputContextWindow interface {
	InputContextWindow() int64
}
    InputContextWindow is an optional model capability reporting usable input
    tokens without I/O. Shared context windows must already reserve model
    output; zero means unknown. It does not enable any context-management
    policy.

type InputTokenCounter interface {
	CountInputTokens(context.Context, Request) (TokenCount, error)
}
    InputTokenCounter is an optional model capability. Requests remain
    read-only.

type JSON struct {
	// Has unexported fields.
}
    JSON retains exact JSON bytes as immutable text. Zero means an absent value.
    Construction retains invalid syntax; consumers decide whether to reject it.

func NewJSON(raw []byte) JSON
    NewJSON freezes raw bytes, distinguishing a nil value from present empty
    data.

func (v JSON) Decode(dst any) error
    Decode decodes the retained JSON without exposing its storage.

func (v JSON) Equal(other JSON) bool
    Equal compares exact presence and bytes.

func (v JSON) Len() int
    Len returns the raw byte length.

func (v JSON) MarshalJSON() ([]byte, error)
    MarshalJSON returns independently owned encoding bytes.

func (v JSON) Present() bool
    Present distinguishes an absent JSON value from present empty data.

func (v JSON) String() string
    String returns the exact raw JSON text.

func (v *JSON) UnmarshalJSON(raw []byte) error
    UnmarshalJSON replaces this value with owned immutable JSON.

func (v JSON) Valid() bool
    Valid reports whether this value can be written as JSON; absent values
    encode as null.

func (v JSON) WriteTo(w io.Writer) (int64, error)
    WriteTo writes raw JSON to a writer.

type List[T any] struct {
	// Has unexported fields.
}
    List is a frozen sequence of immutable values. Its zero value is empty.

func NewList[T any](values []T) List[T]
    NewList freezes sequence order. Elements must themselves be immutable.

func (l List[T]) All() iter.Seq2[int, T]
    All iterates the sequence in order.

func (l List[T]) At(i int) T
    At returns a value at an index, with the same bounds rules as a slice.

func (l List[T]) Len() int
    Len returns the number of values.

func (l List[T]) MarshalJSON() ([]byte, error)
    MarshalJSON encodes the immutable sequence without exposing its storage.

func (l List[T]) Slice(start, end int) List[T]
    Slice returns a read-only subsequence using slice bounds rules.

type Message struct {
	// Has unexported fields.
}
    Message is an immutable conversation payload.

func NewMessage(in MessageInput) Message
    NewMessage freezes editable sequence order, prepares text, and shares
    immutable children.

func (m Message) BackgroundResults() List[ToolResult]
    BackgroundResults returns retained outcomes excluded from native provider
    messages.

func (m Message) Content() []ContentPart
    Content returns owned ordered parts, sharing immutable images. Nil denotes
    legacy text.

func (m Message) Equal(n Message) bool
    Equal compares complete messages, including native replay.

func (m Message) Input() MessageInput
    Input creates an editable construction value. Escaped text is decoded on
    demand.

func (m Message) MarshalJSON() ([]byte, error)
    MarshalJSON encodes this value without exposing its storage.

func (m Message) PreparedText() PreparedText
    PreparedText returns the reusable immutable JSON text without decoding it.

func (m Message) Reasoning() List[string]
    Reasoning returns immutable reasoning.

func (m Message) Replay() Replay
    Replay returns immutable replay.

func (m Message) Role() Role
    Role returns immutable role.

func (m Message) Text() string
    Text returns original text, decoding escaped canonical storage on demand.

func (m Message) ToolCalls() List[ToolCall]
    ToolCalls returns immutable tool calls.

func (m Message) ToolResults() List[ToolResult]
    ToolResults returns immutable tool results.

func (m *Message) UnmarshalJSON(raw []byte) error
    UnmarshalJSON replaces this value with a newly frozen message.

func (m Message) WithReplay(replay Replay) Message
    WithReplay replaces native replay while sharing unchanged immutable
    payloads.

func (m Message) WithToolCalls(calls []ToolCall) Message
    WithToolCalls replaces call order while sharing unchanged immutable
    payloads.

func (m Message) WithToolResults(results []ToolResult) Message
    WithToolResults replaces result order while sharing unchanged immutable
    payloads.

func (m Message) WithoutReasoning() Message
    WithoutReasoning removes readable reasoning while sharing other payloads.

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
    MessageInput constructs a message from editable fields and immutable
    children.

type Metadata struct {
	ResponseID             string          `json:"response_id,omitempty"`
	Model                  string          `json:"model,omitempty"`
	ServiceTier            string          `json:"service_tier,omitempty"`
	StopReason             string          `json:"stop_reason,omitempty"`
	ReasoningContext       string          `json:"reasoning_context,omitempty"`
	PromptCacheDiagnostics json.RawMessage `json:"prompt_cache_diagnostics,omitempty"`
	InputTransformations   json.RawMessage `json:"input_transformations,omitempty"`
}
    Metadata contains provider diagnostics without native response content.

func (m Metadata) Clone() Metadata

type Model interface {
	// ModelID returns the stable configured identifier without I/O. It must be
	// safe for concurrent use; wrappers forward the underlying model's ID.
	ModelID() string
	Generate(context.Context, Request) (Response, error)
}
    Model implementations must permit concurrent Generate calls and treat
    requests as read-only. Conversation state belongs to the caller,
    not the model. Generate transfers ownership of mutable response fields to
    the caller; an implementation must not subsequently mutate or reuse their
    backing storage.

type PreparedText struct {
	// Has unexported fields.
}
    PreparedText retains immutable text in a reusable JSON representation.
    Its zero value is empty text. String decodes escaped text on demand without
    caching it.

func NewPreparedText(raw string) PreparedText
    NewPreparedText prepares text once, retaining only its canonical
    representation. Invalid UTF-8 retains exact raw bytes and a recipe for JSON
    replacement escaping.

func (p PreparedText) Empty() bool
    Empty reports whether the original text is empty.

func (p PreparedText) Equal(other PreparedText) bool
    Equal compares original text values without decoding canonical
    representations.

func (p PreparedText) JSONParts() iter.Seq[string]
    JSONParts yields immutable spans forming one JSON string, including quotes.
    The spans remain valid independently of this value and may be shared by
    requests.

func (p PreparedText) Len() int
    Len returns the original text's byte length without decoding it.

func (p PreparedText) MarshalJSON() ([]byte, error)
    MarshalJSON returns an independently owned encoding of the text.

func (p PreparedText) String() string
    String returns the original text. Escaped canonical text requires decoding.

type Replay struct {
	// Has unexported fields.
}
    Replay retains provider-scoped ordered native JSON, including opaque
    reasoning. It is excluded from ordinary conversation JSON.

func NewReplay(provider, model, endpoint string, blocks []JSON) Replay
    NewReplay freezes the order of already immutable native blocks.

func (r Replay) Blocks() List[JSON]
    Blocks returns immutable blocks.

func (r Replay) Empty() bool
    Empty returns immutable empty.

func (r Replay) Endpoint() string
    Endpoint returns immutable endpoint.

func (r Replay) Equal(other Replay) bool
    Equal returns immutable equal.

func (r Replay) Model() string
    Model returns immutable model.

func (r Replay) Provider() string
    Provider returns immutable provider.

type Request struct {
	// Has unexported fields.
}
    Request is immutable system guidance, conversation, and tool definitions.

func NewRequest(in RequestInput) Request
    NewRequest prepares system text and freezes order without duplicating
    message payloads.

func PrepareImageInput(m Model, req Request, enabled bool) (Request, error)
    PrepareImageInput projects images for one destination without modifying
    retained history.

func (r Request) Equal(other Request) bool
    Equal compares complete requests.

func (r Request) Input() RequestInput
    Input returns independent editable order slices, separating retained
    messages from the request-only suffix, and decodes system text on demand.

func (r Request) Messages() List[Message]
    Messages returns the complete immutable sequence, including the request-only
    suffix.

func (r Request) PreparedSystemPrompt() PreparedText
    PreparedSystemPrompt returns reusable immutable system text without
    decoding.

func (r Request) RequestOnlyMessages() List[Message]
    RequestOnlyMessages returns the immutable temporary suffix of Messages.

func (r Request) SystemPrompt() string
    SystemPrompt returns immutable system prompt.

func (r Request) Tools() List[ToolDefinition]
    Tools returns immutable tools.

type RequestInput struct {
	SystemPrompt string
	// Messages contains retained conversation; RequestOnlyMessages follows it on the wire.
	Messages []Message
	Tools    []ToolDefinition
	// RequestOnlyMessages is a temporary suffix included in this request, not retained history.
	RequestOnlyMessages []Message
}
    RequestInput constructs a request with editable order and immutable values.

type Response struct {
	InputTokenCount *TokenCount
	Message         Message
	StopReason      StopReason
	Usage           Usage
	Metadata        Metadata
}

type Role string

const (
	User      Role = "user"
	Assistant Role = "assistant"
	Tool      Role = "tool"
)
type StopReason string

const (
	Complete    StopReason = "complete"
	ToolCalls   StopReason = "tool_calls"
	OutputLimit StopReason = "output_limit"
	Refusal     StopReason = "refusal"
	Blocked     StopReason = "blocked"
)
type TokenCount struct {
	Known    bool   `json:"known"`
	Tokens   int64  `json:"tokens"`
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model,omitempty"`
	Source   string `json:"source,omitempty"`
	Accuracy string `json:"accuracy,omitempty"`
}
    TokenCount describes one complete request; Known distinguishes absence from
    zero.

type ToolCall struct {
	// Has unexported fields.
}
    ToolCall is an immutable invocation including provider correlation.

func NewToolCall(in ToolCallInput) ToolCall
    NewToolCall freezes invocation arguments and identity.

func (c ToolCall) Arguments() JSON
    Arguments returns immutable arguments.

func (c ToolCall) ID() string
    ID returns immutable i d.

func (c ToolCall) Input() ToolCallInput
    Input returns an independently editable construction value.

func (c ToolCall) MarshalJSON() ([]byte, error)
    MarshalJSON encodes this value without exposing its storage.

func (c ToolCall) Name() string
    Name returns immutable name.

func (c ToolCall) ProviderID() string
    ProviderID returns immutable provider i d.

func (c *ToolCall) UnmarshalJSON(raw []byte) error
    UnmarshalJSON replaces this call with a newly frozen construction value.

func (c ToolCall) WithIdentity(id, providerID string) ToolCall
    WithIdentity returns a call with public and provider correlation changed.

type ToolCallInput struct {
	ID         string
	ProviderID string
	Name       string
	Arguments  json.RawMessage
}
    ToolCallInput constructs a call from editable argument bytes.

type ToolDefinition struct {
	// Has unexported fields.
}
    ToolDefinition contains immutable tool guidance and schemas.

func NewToolDefinition(in ToolDefinitionInput) (ToolDefinition, error)
    NewToolDefinition freezes both schemas, rejecting values JSON cannot
    represent.

func (d ToolDefinition) Description() string
    Description returns immutable description.

func (d ToolDefinition) Input() ToolDefinitionInput
    Input decodes independently owned editable schemas.

func (d ToolDefinition) MarshalJSON() ([]byte, error)
    MarshalJSON encodes this value without exposing its storage.

func (d ToolDefinition) Name() string
    Name returns immutable name.

func (d ToolDefinition) OutputSchema() JSON
    OutputSchema returns immutable output schema.

func (d ToolDefinition) Parameters() JSON
    Parameters returns immutable parameters.

func (d *ToolDefinition) UnmarshalJSON(raw []byte) error
    UnmarshalJSON replaces this definition with frozen, number-preserving
    schemas.

type ToolDefinitionInput struct {
	Name         string
	Description  string
	Parameters   map[string]any
	OutputSchema map[string]any
}
    ToolDefinitionInput constructs a definition from mutable schema objects.

type ToolError struct {
	Message string `json:"message"`
}
    ToolError describes a tool failure. Returned values contain no shared state.

type ToolResult struct {
	// Has unexported fields.
}
    ToolResult contains immutable validated data and execution metadata.

func NewToolResult(in ToolResultInput) ToolResult
    NewToolResult freezes result bytes and execution metadata.

func (r ToolResult) CallID() string
    CallID returns immutable call i d.

func (r ToolResult) Content() []ContentPart
    Content returns independently owned ordered parts; nil means JSON rendering.

func (r ToolResult) Data() JSON
    Data returns exact immutable input JSON. Canonical prepared results decode
    on demand.

func (r ToolResult) DataLen() int
    DataLen returns the original input JSON byte length without decoding its
    storage.

func (r ToolResult) Envelope() string
    Envelope returns provider-visible data and status. Prepared results decode
    on demand.

func (r ToolResult) Equal(other ToolResult) bool
    Equal compares result values, including transport correlation and execution
    metadata.

func (r ToolResult) Error() ToolError
    Error returns immutable error.

func (r ToolResult) HasError() bool
    HasError returns immutable has error.

func (r ToolResult) HasWork() bool
    HasWork returns immutable has work.

func (r ToolResult) Input() ToolResultInput
    Input returns an independently editable construction value.

func (r ToolResult) MarshalJSON() ([]byte, error)
    MarshalJSON encodes this value without exposing its storage.

func (r ToolResult) Name() string
    Name returns immutable name.

func (r ToolResult) PreparedEnvelope() PreparedText
    PreparedEnvelope returns reusable JSON-string storage for the provider
    envelope. Noncanonical or invalid input retains exact raw data and is
    encoded on demand.

func (r ToolResult) ProviderID() string
    ProviderID returns immutable provider i d.

func (r *ToolResult) UnmarshalJSON(raw []byte) error
    UnmarshalJSON replaces this result with a newly frozen construction value.

func (r ToolResult) WithCorrelation(providerID, name string) ToolResult
    WithCorrelation returns a result with request-only correlation changed.

func (r ToolResult) Work() work.Info
    Work returns immutable work.

type ToolResultInput struct {
	CallID     string
	ProviderID string
	Name       string
	Data       json.RawMessage
	Content    []ContentPart
	Error      *ToolError
	Work       *work.Info
}
    ToolResultInput constructs a result from independently editable fields.

type Usage struct {
	ReasoningTokens   *int64 `json:"reasoning_tokens,omitempty"`
	CachedInputTokens *int64 `json:"cached_input_tokens,omitempty"`
	CacheWriteTokens  *int64 `json:"cache_write_tokens,omitempty"`
	InputTokens       int64  `json:"input_tokens"`
	OutputTokens      int64  `json:"output_tokens"`
	TotalTokens       int64  `json:"total_tokens"`
}
    Usage retains provider-native totals. Detail counters must not be added to
    totals. OpenAI reasoning is a subset of output; Gemini thought tokens are
    separate.

func (u *Usage) Add(other Usage)

func (u Usage) Clone() Usage
```
