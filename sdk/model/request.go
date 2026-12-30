package model

import (
	"slices"
)

// RequestInput constructs a request with editable order and immutable values.
type RequestInput struct {
	SystemPrompt   string
	ProviderMCP    []ProviderMCP
	ToolNamespaces []ToolNamespace
	// Messages contains retained conversation; RequestOnlyMessages follows it on the wire.
	Messages    []Message
	Tools       []ToolDefinition
	ActiveTools []ToolDefinition
	ToolUpdates []ToolUpdate
	// ToolExposures records retrieved schemas paired with their retained positions.
	ToolExposures []ToolExposure
	// ToolReplayStart is the retained position at which a prior native prefix restarted.
	ToolReplayStart int
	// RequestOnlyMessages is a temporary suffix included in this request, not retained history.
	RequestOnlyMessages []Message
}

// Request is immutable system guidance, conversation, and tool definitions.
type Request struct {
	systemPrompt     PreparedText
	providerMCP      []ProviderMCP
	toolNamespaces   []ToolNamespace
	messages         List[Message]
	tools            List[ToolDefinition]
	activeTools      List[ToolDefinition]
	activeToolsSet   bool
	toolUpdates      List[ToolUpdate]
	toolExposures    List[ToolExposure]
	toolReplayStart  int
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
		messages = NewList(in.Messages)
	}
	return Request{
		providerMCP: CloneProviderMCP(in.ProviderMCP), toolNamespaces: CloneToolNamespaces(in.ToolNamespaces),
		systemPrompt: NewPreparedText(in.SystemPrompt), messages: messages,
		tools: NewList(in.Tools), activeTools: NewList(in.ActiveTools), activeToolsSet: in.ActiveTools != nil,
		toolUpdates: NewList(in.ToolUpdates), requestOnlyCount: len(in.RequestOnlyMessages),
		toolExposures: NewList(in.ToolExposures), toolReplayStart: in.ToolReplayStart,
	}
}

// SystemPrompt returns the system text, decoding prepared storage on demand.
func (r Request) SystemPrompt() string { return r.systemPrompt.String() }

// PreparedSystemPrompt returns reusable immutable system text without decoding.
func (r Request) PreparedSystemPrompt() PreparedText { return r.systemPrompt }

// Messages returns the complete immutable sequence, including the request-only suffix.
func (r Request) Messages() List[Message] { return r.messages }

// RequestOnlyMessages returns the immutable temporary suffix of Messages.
func (r Request) RequestOnlyMessages() List[Message] {
	return r.messages.Slice(r.messages.Len()-r.requestOnlyCount, r.messages.Len())
}

// Tools lists definitions exposed to the model for this request.
func (r Request) Tools() List[ToolDefinition] { return r.tools }

// ActiveTools returns the current definitions when the leading roster has changed.
func (r Request) ActiveTools() List[ToolDefinition] {
	if r.activeToolsSet {
		return r.activeTools
	}
	return r.tools
}

// ToolUpdates returns ordered changes to the leading tool definitions.
func (r Request) ToolUpdates() List[ToolUpdate] { return r.toolUpdates }

// ToolExposures returns the recorded schemas eligible for provider projection.
func (r Request) ToolExposures() List[ToolExposure] { return r.toolExposures }

// ToolReplayStart returns the retained position of the last native prefix restart.
func (r Request) ToolReplayStart() int { return r.toolReplayStart }

// ProviderMCP returns provider-owned MCP connection declarations.
func (r Request) ProviderMCP() List[ProviderMCP] { return NewList(CloneProviderMCP(r.providerMCP)) }

// ToolNamespaces returns groups of ZenLoop-owned functions.
func (r Request) ToolNamespaces() List[ToolNamespace] {
	return NewList(CloneToolNamespaces(r.toolNamespaces))
}

// Input returns independent editable order slices, separating retained messages
// from the request-only suffix, and decodes system text on demand.
func (r Request) Input() RequestInput {
	boundary := r.messages.Len() - r.requestOnlyCount
	return RequestInput{
		ProviderMCP: CloneProviderMCP(r.providerMCP), ToolNamespaces: CloneToolNamespaces(r.toolNamespaces),
		SystemPrompt: r.SystemPrompt(), Messages: slices.Clone(r.messages.values[:boundary]),
		Tools: slices.Clone(r.tools.values), ActiveTools: slices.Clone(r.activeTools.values), ToolUpdates: slices.Clone(r.toolUpdates.values), RequestOnlyMessages: slices.Clone(r.messages.values[boundary:]),
		ToolExposures: slices.Clone(r.toolExposures.values), ToolReplayStart: r.toolReplayStart,
	}
}

// Equal compares complete requests.
func (r Request) Equal(other Request) bool {
	if !r.samePrefixSettings(other) || r.messages.Len() != other.messages.Len() ||
		r.requestOnlyCount != other.requestOnlyCount ||
		!slices.EqualFunc(r.toolUpdates.values, other.toolUpdates.values, ToolUpdate.Equal) {
		return false
	}
	for i, m := range r.messages.All() {
		if !m.Equal(other.messages.At(i)) {
			return false
		}
	}
	return true
}

func (r Request) samePrefixSettings(other Request) bool {
	return equalProviderMCP(r.providerMCP, other.providerMCP) &&
		slices.EqualFunc(r.toolNamespaces, other.toolNamespaces, func(a, b ToolNamespace) bool {
			return a.Name == b.Name && a.Description == b.Description && slices.Equal(a.Tools, b.Tools)
		}) &&
		r.systemPrompt.Equal(other.systemPrompt) &&
		slices.Equal(r.tools.values, other.tools.values) &&
		r.activeToolsSet == other.activeToolsSet &&
		slices.Equal(r.activeTools.values, other.activeTools.values) &&
		r.toolReplayStart == other.toolReplayStart &&
		slices.Equal(r.toolExposures.values, other.toolExposures.values)
}

// IsPrefixOf reports whether the other request extends this request with only
// trailing messages and tool updates. It conservatively rejects changes to
// provider-visible configuration or to a message's retained or request-only role.
func (r Request) IsPrefixOf(other Request) bool {
	count := r.messages.Len()
	if count > other.messages.Len() || !r.samePrefixSettings(other) {
		return false
	}
	boundary := other.messages.Len() - other.requestOnlyCount
	if r.requestOnlyCount == 0 {
		if boundary < count {
			return false
		}
	} else if boundary != count-r.requestOnlyCount {
		return false
	}
	updates := r.toolUpdates.Len()
	if updates > other.toolUpdates.Len() ||
		!slices.EqualFunc(r.toolUpdates.values, other.toolUpdates.values[:updates], ToolUpdate.Equal) {
		return false
	}
	for _, update := range other.toolUpdates.values[updates:] {
		if update.BeforeMessage < count {
			return false
		}
	}
	return slices.EqualFunc(r.messages.values, other.messages.values[:count], Message.Equal)
}

// DeferredNamespaceDescriptions supplies searchable group metadata to flat catalogs.
func (r Request) DeferredNamespaceDescriptions() map[string]string {
	if len(r.toolNamespaces) == 0 {
		return nil
	}
	descriptions := make(map[string]string)
	for _, group := range r.toolNamespaces {
		for _, name := range group.Tools {
			descriptions[name] = "\nNamespace " + group.Name + ": " + group.Description
		}
	}
	return descriptions
}
