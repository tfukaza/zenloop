package sdk

import (
 "github.com/tfukaza/zenloop/sdk/internal/tools"
	"iter"
	"slices"

	"github.com/tfukaza/zenloop/sdk/internal/conversation"

	"github.com/tfukaza/zenloop/sdk/internal/toolreplay"
	"github.com/tfukaza/zenloop/sdk/model"
)

// MessageID identifies a retained message independently of its position.
type MessageID string

// ContextMessage contains immutable message data and independently editable scalar metadata.
type ContextMessage struct {
	ID      MessageID
	Message model.Message
	// Kind labels application-generated entries. The SDK reserves its runtime kinds.
	// Ordinary user and assistant messages leave this field empty.
	Kind          string               `json:",omitempty"`
	Runtime       RuntimeContextRecord `json:",omitzero"`
	toolState     *toolreplay.State
	toolExposures []ToolExposure
}

// ToolExposure identifies a provider-activated definition independently of the transcript.
type ToolExposure struct {
	ID         MessageID            `json:"id"`
	Definition model.ToolDefinition `json:"definition"`
	Provider   string               `json:"provider,omitempty"`
	Model      string               `json:"model,omitempty"`
}

func (e ToolExposure) matches(identity model.Identity) bool {
	return (identity.Provider == "" || identity.Provider == e.Provider) &&
		(identity.Model == "" || identity.Model == e.Model)
}

// ToolExposureID identifies a definition in a retained search result.
func ToolExposureID(result MessageID, name string) MessageID {
	return MessageID("tool-exposure/" + string(result) + "/" + name)
}

// ContextWindow is an immutable snapshot of conversation order and payloads.
type ContextWindow struct{ messages []ContextMessage }

// ContextWindowInput constructs an editable conversation order.
type ContextWindowInput struct {
	Messages      []ContextMessage
	ToolExposures []ToolExposure
	// ResetToolTimeline starts a new provider request prefix after a supported context reset.
	ResetToolTimeline bool
}

// NewContextWindow freezes message order; message payloads are immutable.
func NewContextWindow(input ContextWindowInput) ContextWindow {
	messages := slices.Clone(input.Messages)
	if input.ResetToolTimeline {
		for i := range messages {
			messages[i].toolState, messages[i].toolExposures = nil, nil
		}
	}
	if len(messages) > 0 && input.ToolExposures != nil {
		for i := range messages {
			messages[i].toolExposures = nil
		}
		messages[0].toolExposures = slices.Clone(input.ToolExposures)
	}
	return ContextWindow{messages: messages}
}

// ToolExposures returns an independently owned compacted tool baseline.
func (w ContextWindow) ToolExposures() []ToolExposure {
	for _, entry := range w.messages {
		if len(entry.toolExposures) > 0 {
			return slices.Clone(entry.toolExposures)
		}
	}
	return nil
}

// Len returns the number of messages; At accepts indexes 0 through Len()-1.
func (w ContextWindow) Len() int { return len(w.messages) }

// At returns the message at position i in conversation order, oldest first. It
// panics when i is out of range.
func (w ContextWindow) At(i int) ContextMessage { return w.messages[i] }

// All yields each position and message from oldest to newest. The sequence
// ranges over this snapshot and never observes later edits to the session.
func (w ContextWindow) All() iter.Seq2[int, ContextMessage] { return slices.All(w.messages) }

// Input returns independently editable message order.
func (w ContextWindow) Input() ContextWindowInput {
	return ContextWindowInput{Messages: slices.Clone(w.messages), ToolExposures: w.ToolExposures()}
}

// Equal compares ordered identities, kinds, and immutable message payloads.
func (w ContextWindow) Equal(other ContextWindow) bool {
	if w.Len() != other.Len() {
		return false
	}
	for i, m := range w.All() {
		n := other.At(i)
		if m.ID != n.ID || m.Kind != n.Kind || m.Runtime != n.Runtime || !m.Message.Equal(n.Message) || !slices.Equal(m.toolExposures, n.toolExposures) || !m.toolState.Equal(n.toolState) {
			return false
		}
	}
	return true
}

// ContextUnit is an ordinary message or a complete assistant/tool batch.
type ContextUnit struct {
	ID       MessageID
	messages model.List[ContextMessage]
}

// Messages returns this complete unit's immutable message sequence.
func (u ContextUnit) Messages() model.List[ContextMessage] { return u.messages }

// ToolExposures returns validated definitions carried in the complete search exchange.
func (u ContextUnit) ToolExposures() []ToolExposure {
	exposures := u.clientToolExposures()
	entry := u.messages.At(0)
	if state := entry.toolState; state != nil {
		for _, definitions := range [][]model.ToolDefinition{state.Carried, state.Loaded} {
			for _, definition := range definitions {
				exposures = append(exposures, ToolExposure{
					ID: ToolExposureID(entry.ID, definition.Name()), Definition: definition,
					Provider: state.Model.Provider, Model: state.Model.Model,
				})
			}
		}
	}
	return exposures
}

func (u ContextUnit) clientToolExposures() []ToolExposure {
	if u.messages.Len() != 2 {
		return nil
	}
	return clientToolExposures(u.messages.At(0), u.messages.At(1))
}

func clientToolExposures(callMessage, resultMessage ContextMessage) []ToolExposure {
	native := callMessage.Message.Replay()
	if native.Empty() {
		return nil
	}
	var exposures []ToolExposure
	for _, call := range callMessage.Message.ToolCalls().All() {
		if call.Name() != tools.SearchName {
			continue
		}
		for _, result := range resultMessage.Message.ToolResults().All() {
			if result.CallID() != call.ID() || result.Name() != call.Name() || result.HasError() {
				continue
			}
			for _, definition := range result.SchemaTools().All() {
				exposures = append(exposures, ToolExposure{
					ID: ToolExposureID(resultMessage.ID, definition.Name()), Definition: definition,
					Provider: native.Provider(), Model: native.Model(),
				})
			}
		}
	}
	return exposures
}

// contextUnits groups validated messages without copying their payloads.
func contextUnits(messages []ContextMessage) ([]ContextUnit, error) {
	units := make([]ContextUnit, 0, len(messages))
	for i := 0; i < len(messages); {
		var next *ContextMessage
		if i+1 < len(messages) {
			next = &messages[i+1]
		}
		width, err := validateUnit(messages[i], next)
		if err != nil {
			return nil, err
		}
		units = append(units, ContextUnit{ID: messages[i].ID, messages: model.NewList(messages[i : i+width : i+width])})
		i += width
	}
	return units, nil
}

// MessageCursor traverses a fixed snapshot backward.
type MessageCursor struct {
	messages []ContextMessage
	pos      int
}

// MessageCursor constructs a backward cursor after the last message.
func (w ContextWindow) MessageCursor() *MessageCursor {
	m := make([]ContextMessage, len(w.messages))
	for i, v := range w.messages {
		m[i] = v
	}
	return &MessageCursor{m, len(m)}
}

// Prev returns the preceding message, or false at the beginning.
func (c *MessageCursor) Prev() (ContextMessage, bool) {
	if c.pos == 0 {
		return ContextMessage{}, false
	}
	c.pos--
	return c.messages[c.pos], true
}

// UnitCursor traverses complete units in a fixed snapshot backward.
type UnitCursor struct {
	units []ContextUnit
	pos   int
}

// UnitCursor validates complete tool relationships and creates a backward cursor.
func (w ContextWindow) UnitCursor() (*UnitCursor, error) {
	messages := make([]ContextMessage, len(w.messages))
	for i, m := range w.messages {
		messages[i] = m
	}
	return ownedUnitCursor(messages)
}

func ownedUnitCursor(messages []ContextMessage) (*UnitCursor, error) {
	units, err := contextUnits(messages)
	if err != nil {
		return nil, err
	}
	return &UnitCursor{units: units, pos: len(units)}, nil
}

// Prev returns the preceding complete unit, or false at the beginning.
func (c *UnitCursor) Prev() (ContextUnit, bool) {
	if c.pos == 0 {
		return ContextUnit{}, false
	}
	c.pos--
	return c.units[c.pos], true
}

type messageNode struct {
	// Payloads are immutable after admission; edits replace nodes or their order.
	value      ContextMessage
	prev, next *messageNode
}

type messageList struct {
	head, tail *messageNode
	nodes      map[MessageID]*messageNode
}

func (l *messageList) appendEntry(m ContextMessage) {
	if l.nodes == nil {
		l.nodes = make(map[MessageID]*messageNode)
	}
	n := &messageNode{value: m, prev: l.tail}
	if l.tail != nil {
		l.tail.next = n
	} else {
		l.head = n
	}
	l.tail = n
	l.nodes[m.ID] = n
}

func (l *messageList) snapshot() ContextWindow {
	w := ContextWindow{messages: make([]ContextMessage, 0, len(l.nodes))}
	for n := l.head; n != nil; n = n.next {
		w.messages = append(w.messages, n.value)
	}
	return w
}

func (l *messageList) messages() []model.Message {
	if len(l.nodes) == 0 {
		return nil
	}
	out := make([]model.Message, 0, len(l.nodes))
	for n := l.head; n != nil; n = n.next {
		out = append(out, n.value.Message)
	}
	return out
}

func (l *messageList) unlink(n *messageNode) {
	if n.prev != nil {
		n.prev.next = n.next
	} else {
		l.head = n.next
	}
	if n.next != nil {
		n.next.prev = n.prev
	} else {
		l.tail = n.prev
	}
	n.prev = nil
	n.next = nil
}

func (l *messageList) before(n, anchor *messageNode) {
	if anchor == nil {
		n.prev = l.tail
		if l.tail != nil {
			l.tail.next = n
		} else {
			l.head = n
		}
		l.tail = n
		return
	}
	n.prev = anchor.prev
	n.next = anchor
	if anchor.prev != nil {
		anchor.prev.next = n
	} else {
		l.head = n
	}
	anchor.prev = n
}

// validate inspects retained messages without constructing public snapshots.
func (l *messageList) validate() error {
	for n := l.head; n != nil; n = n.next {
		var next *ContextMessage
		if n.next != nil {
			next = &n.next.value
		}
		width, err := validateUnit(n.value, next)
		if err != nil {
			return err
		}
		if width == 2 {
			n = n.next
		}
	}
	return nil
}

// validateUnit checks one ordinary message or one complete assistant/tool batch.
func validateUnit(m ContextMessage, next *ContextMessage) (int, error) {
	if hasRuntimeEntry(m) != (m.Message.Role() == model.Developer) {
		return 0, editError("invalid app-authored message %q", m.ID)
	}
	if catalogKind(m.Kind) && (m.Runtime.Key == "" || m.Runtime.Revision == 0 || (m.Kind == RuntimeBaselineKind && m.Runtime.Removed)) {
		return 0, editError("invalid catalog record %q", m.ID)
	}
	var following *model.Message
	if next != nil {
		following = &next.Message
	}
	width, err := conversation.ValidateUnit(string(m.ID), m.Message, following, ErrInvalidResponse)
	if err != nil {
		return 0, &ContextEditError{Err: err}
	}
	return width, nil
}
