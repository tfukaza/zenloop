package sdk

import (
	"errors"
	"fmt"
	"iter"
	"slices"

	"github.com/tfukaza/zenloop/sdk/model"
)

// MessageID identifies a retained message independently of its position.
type MessageID string

// ContextMessage contains immutable message data and independently editable scalar metadata.
type ContextMessage struct {
	ID      MessageID
	Message model.Message
	// Kind labels application-generated entries. The SDK assigns no semantics
	// to it; ordinary user/model messages leave it empty.
	Kind string `json:",omitempty"`
}

// ContextWindow is an immutable snapshot of conversation order and payloads.
type ContextWindow struct{ messages []ContextMessage }

// ContextWindowInput constructs an editable conversation order.
type ContextWindowInput struct{ Messages []ContextMessage }

// NewContextWindow freezes message order; message payloads are immutable.
func NewContextWindow(input ContextWindowInput) ContextWindow {
	return ContextWindow{messages: slices.Clone(input.Messages)}
}

// Len returns the number of values.
func (w ContextWindow) Len() int { return len(w.messages) }

// At returns the indexed immutable value.
func (w ContextWindow) At(i int) ContextMessage { return w.messages[i] }

// All iterates values in order.
func (w ContextWindow) All() iter.Seq2[int, ContextMessage] { return slices.All(w.messages) }

// Input returns independently editable message order.
func (w ContextWindow) Input() ContextWindowInput {
	return ContextWindowInput{Messages: slices.Clone(w.messages)}
}

// Window returns an immutable snapshot of the editor's list, including edits
// made earlier in this callback. It rejects calls after the editing scope expires.
func (e *ContextEditor) Window() (window ContextWindow, err error) {
	err = e.apply(func() error { window = e.list.snapshot(); return nil })
	return
}

// Replace atomically installs a validated, owned window. Existing IDs must belong
// to this editor's current window; empty IDs receive new identities. The operation
// records one transcript mutation before modifying memory. Native replay remains immutable.
func (e *ContextEditor) Replace(window ContextWindow) error {
	return e.apply(func() error {
		var next messageList
		for _, entry := range window.messages {
			if entry.ID == "" {
				entry.ID = MessageID(newInternalID())
			} else if e.list.nodes[entry.ID] == nil {
				return editError("unknown replacement message %q", entry.ID)
			}
			if next.nodes[entry.ID] != nil {
				return editError("duplicate replacement message %q", entry.ID)
			}
			next.appendEntry(entry)
		}
		if err := next.validate(); err != nil {
			return err
		}
		change := contextMutation{Kind: "replace"}
		if e.record != nil {
			change.Messages = next.snapshot().messages
		}
		return e.commit(change, func() { *e.list = next })
	})
}

// ContextEditCallback may change the working list while its editor is valid.
type ContextEditCallback func(ctx ContextEditContext) error

// ContextEditError describes an unsupported or invalid list operation.
type ContextEditError struct{ Err error }

// Error returns immutable error.
func (e *ContextEditError) Error() string { return "context edit: " + e.Err.Error() }

// Unwrap returns immutable unwrap.
func (e *ContextEditError) Unwrap() error { return e.Err }

// ErrEditorExpired indicates that an editor escaped its callback.
var ErrEditorExpired = errors.New("context editor is no longer active")

func editError(format string, args ...any) error {
	return &ContextEditError{fmt.Errorf(format, args...)}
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

func (l *messageList) appendMessage(m model.Message) MessageID {
	id := MessageID(newInternalID())
	l.appendEntry(ContextMessage{ID: id, Message: m})
	return id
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
	switch m.Message.Role() {
	case model.User:
		if m.Message.ToolCalls().Len() > 0 || m.Message.ToolResults().Len() > 0 {
			return 0, editError("user message contains tool data")
		}
	case model.Assistant:
		if m.Message.ToolResults().Len() > 0 {
			return 0, editError("assistant message contains tool results")
		}
		if m.Message.ToolCalls().Len() == 0 {
			return 1, nil
		}
		if err := validateCalls(m.Message.ToolCalls()); err != nil {
			return 0, editError("%v", err)
		}
		if next == nil {
			return 0, editError("missing results for %q", m.ID)
		}
		r := next.Message
		if r.Role() != model.Tool || r.ToolResults().Len() != m.Message.ToolCalls().Len() || r.ToolCalls().Len() > 0 {
			return 0, editError("incomplete tool batch for %q", m.ID)
		}
		for i, call := range m.Message.ToolCalls().All() {
			result := r.ToolResults().At(i)
			if result.CallID() != call.ID() || result.Name() != call.Name() {
				return 0, editError("mismatched tool result for %q", call.ID())
			}
		}
		return 2, nil
	case model.Tool:
		return 0, editError("orphan tool result %q", m.ID)
	default:
		return 0, editError("unsupported message role %q", m.Message.Role())
	}
	return 1, nil
}

// ContextEditor exposes ID-based operations during one scoped callback only.
// Operations take effect in order; earlier successful operations are not undone
// when a subsequent operation or the callback returns an error. Expiration releases
// the editor's references to its agent and editing context.
type ContextEditor struct {
	list       *messageList
	access     func(func() error) error
	record     func(contextMutation) error
	checkpoint func() error
	changed    bool
	notify     func()
}

func newContextEditor(l *messageList, access func(func() error) error) *ContextEditor {
	return &ContextEditor{list: l, access: access}
}
func (e *ContextEditor) apply(f func() error) error {
	if e == nil || e.access == nil {
		return ErrEditorExpired
	}
	return e.access(f)
}

// commit buffers a validated mutation before changing the working list.
func (e *ContextEditor) commit(change contextMutation, apply func()) error {
	if e.record != nil {
		if err := e.record(change); err != nil {
			return err
		}
	}
	var previous ContextWindow
	if e.checkpoint != nil {
		previous = e.list.snapshot()
	}
	apply()
	if e.checkpoint != nil {
		if err := e.checkpoint(); err != nil {
			*e.list = messageList{}
			for _, entry := range previous.messages {
				e.list.appendEntry(entry)
			}
			return err
		}
	}
	e.changed = true
	if e.notify != nil {
		e.notify()
	}
	return nil
}

// IDs returns message identities in current order.
func (e *ContextEditor) IDs() (ids []MessageID, err error) {
	err = e.apply(func() error {
		for n := e.list.head; n != nil; n = n.next {
			ids = append(ids, n.value.ID)
		}
		return nil
	})
	return
}

// Get returns an independent message snapshot.
func (e *ContextEditor) Get(id MessageID) (m ContextMessage, err error) {
	err = e.apply(func() error {
		n := e.list.nodes[id]
		if n == nil {
			return editError("unknown message %q", id)
		}
		m = n.value
		return nil
	})
	return
}

// AppendUser appends user-role text and returns its stable identity.
func (e *ContextEditor) AppendUser(text string) (id MessageID, err error) {
	err = e.apply(func() error {
		entry := ContextMessage{ID: MessageID(newInternalID()), Message: model.NewMessage(model.MessageInput{Role: model.User, Text: text})}
		err := e.commit(contextMutation{Kind: "append", Message: &entry}, func() { e.list.appendEntry(entry) })
		if err == nil {
			id = entry.ID
		}
		return err
	})
	return
}

// InsertUserBefore inserts user-role text immediately before an existing message.
func (e *ContextEditor) InsertUserBefore(anchor MessageID, text string) (id MessageID, err error) {
	err = e.apply(func() error {
		a := e.list.nodes[anchor]
		if a == nil {
			return editError("unknown message %q", anchor)
		}
		entry := ContextMessage{ID: MessageID(newInternalID()), Message: model.NewMessage(model.MessageInput{Role: model.User, Text: text})}
		err := e.commit(contextMutation{Kind: "insert", Message: &entry, Before: anchor}, func() {
			e.list.appendEntry(entry)
			n := e.list.nodes[entry.ID]
			e.list.unlink(n)
			e.list.before(n, a)
		})
		if err == nil {
			id = entry.ID
		}
		return err
	})
	return
}
func (e *ContextEditor) find(ids []MessageID) ([]*messageNode, error) {
	out := make([]*messageNode, 0, len(ids))
	seen := map[MessageID]bool{}
	for _, id := range ids {
		n := e.list.nodes[id]
		if n == nil || seen[id] {
			return nil, editError("unknown or duplicate message %q", id)
		}
		seen[id] = true
		out = append(out, n)
	}
	return out, nil
}

// Remove removes exactly the specified messages, without repairing tool pairs.
func (e *ContextEditor) Remove(ids ...MessageID) error {
	return e.apply(func() error {
		nodes, err := e.find(ids)
		if err != nil {
			return err
		}
		return e.commit(contextMutation{Kind: "remove", MessageIDs: ids}, func() {
			for _, n := range nodes {
				e.list.unlink(n)
				delete(e.list.nodes, n.value.ID)
			}
		})
	})
}

// MoveBefore moves one existing message immediately before another.
func (e *ContextEditor) MoveBefore(id, anchor MessageID) error {
	return e.apply(func() error {
		nodes, err := e.find([]MessageID{id, anchor})
		if err != nil {
			return err
		}
		return e.commit(contextMutation{Kind: "move", MessageIDs: []MessageID{id}, Before: anchor}, func() {
			e.list.unlink(nodes[0])
			e.list.before(nodes[0], nodes[1])
		})
	})
}

// MoveToEnd moves an existing message to the tail.
func (e *ContextEditor) MoveToEnd(id MessageID) error {
	return e.apply(func() error {
		n := e.list.nodes[id]
		if n == nil {
			return editError("unknown message %q", id)
		}
		return e.commit(contextMutation{Kind: "move", MessageIDs: []MessageID{id}}, func() {
			e.list.unlink(n)
			e.list.before(n, nil)
		})
	})
}
func (e *ContextEditor) selectIDs(ids []MessageID) error {
	nodes, err := e.find(ids)
	if err != nil {
		return err
	}
	return e.commit(contextMutation{Kind: "select", MessageIDs: ids}, func() {
		for _, n := range e.list.nodes {
			n.prev, n.next = nil, nil
		}
		e.list.head, e.list.tail = nil, nil
		clear(e.list.nodes)
		for _, n := range nodes {
			e.list.before(n, nil)
			e.list.nodes[n.value.ID] = n
		}
	})
}

// Select retains exactly these messages in the supplied order.
func (e *ContextEditor) Select(ids ...MessageID) error {
	return e.apply(func() error { return e.selectIDs(ids) })
}

// ContextUnit is an ordinary message or a complete assistant/tool batch.
type ContextUnit struct {
	ID       MessageID
	messages model.List[ContextMessage]
}

// Messages returns this complete unit's immutable message sequence.
func (u ContextUnit) Messages() model.List[ContextMessage] { return u.messages }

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

// units borrows payloads only while the editor holds its access lock.
func (e *ContextEditor) units() ([]ContextUnit, error) {
	messages := make([]ContextMessage, 0, len(e.list.nodes))
	for n := e.list.head; n != nil; n = n.next {
		messages = append(messages, n.value)
	}
	return contextUnits(messages)
}
func unitIDs(units []ContextUnit, ids []MessageID) ([]MessageID, error) {
	lookup := map[MessageID]ContextUnit{}
	for _, u := range units {
		lookup[u.ID] = u
	}
	var out []MessageID
	seen := map[MessageID]bool{}
	for _, id := range ids {
		u, ok := lookup[id]
		if !ok || seen[id] {
			return nil, editError("unknown or duplicate unit %q", id)
		}
		seen[id] = true
		for _, m := range u.Messages().All() {
			out = append(out, m.ID)
		}
	}
	return out, nil
}

// SelectUnits retains complete units in the supplied order.
func (e *ContextEditor) SelectUnits(ids ...MessageID) error {
	return e.apply(func() error {
		units, err := e.units()
		if err != nil {
			return err
		}
		messages, err := unitIDs(units, ids)
		if err != nil {
			return err
		}
		return e.selectIDs(messages)
	})
}

// RemoveUnits removes complete units without changing the others' order.
func (e *ContextEditor) RemoveUnits(ids ...MessageID) error {
	return e.apply(func() error {
		units, err := e.units()
		if err != nil {
			return err
		}
		remove, err := unitIDs(units, ids)
		if err != nil {
			return err
		}
		return e.commit(contextMutation{Kind: "remove", MessageIDs: remove}, func() {
			for _, id := range remove {
				n := e.list.nodes[id]
				e.list.unlink(n)
				delete(e.list.nodes, id)
			}
		})
	})
}

// MoveUnitBefore moves a complete unit immediately before another unit.
func (e *ContextEditor) MoveUnitBefore(id, anchor MessageID) error {
	return e.apply(func() error {
		units, err := e.units()
		if err != nil {
			return err
		}
		moving, err := unitIDs(units, []MessageID{id})
		if err != nil {
			return err
		}
		if _, err = unitIDs(units, []MessageID{anchor}); err != nil {
			return err
		}
		if id == anchor {
			return nil
		}
		a := e.list.nodes[anchor]
		return e.commit(contextMutation{Kind: "move", MessageIDs: moving, Before: anchor}, func() {
			for _, mid := range moving {
				n := e.list.nodes[mid]
				e.list.unlink(n)
				e.list.before(n, a)
			}
		})
	})
}

// MessageCursor returns a backward snapshot cursor while the editor is valid.
func (e *ContextEditor) MessageCursor() (c *MessageCursor, err error) {
	err = e.apply(func() error {
		w := e.list.snapshot()
		c = &MessageCursor{messages: w.messages, pos: len(w.messages)}
		return nil
	})
	return
}

// UnitCursor returns a backward snapshot cursor over complete exchanges.
func (e *ContextEditor) UnitCursor() (c *UnitCursor, err error) {
	err = e.apply(func() error {
		var err error
		c, err = ownedUnitCursor(e.list.snapshot().messages)
		return err
	})
	return
}

// Equal compares ordered identities, kinds, and immutable message payloads.
func (w ContextWindow) Equal(other ContextWindow) bool {
	if w.Len() != other.Len() {
		return false
	}
	for i, m := range w.All() {
		n := other.At(i)
		if m.ID != n.ID || m.Kind != n.Kind || !m.Message.Equal(n.Message) {
			return false
		}
	}
	return true
}
