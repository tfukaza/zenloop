package sdk

import (
	"github.com/tfukaza/zenloop/sdk/internal/identity"
	"github.com/tfukaza/zenloop/sdk/model"
)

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

// Window returns an immutable snapshot of the editor's list, including edits
// made earlier in this callback. It rejects calls after the editing scope expires.
func (e *ContextEditor) Window() (window ContextWindow, err error) {
	err = e.apply(func() error { window = e.list.snapshot(); return nil })
	return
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
		entry := ContextMessage{ID: MessageID(identity.Opaque()), Message: model.NewMessage(model.MessageInput{Role: model.User, Text: text})}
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
		entry := ContextMessage{ID: MessageID(identity.Opaque()), Message: model.NewMessage(model.MessageInput{Role: model.User, Text: text})}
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

// Select retains exactly these messages in the supplied order.
func (e *ContextEditor) Select(ids ...MessageID) error {
	return e.apply(func() error { return e.selectIDs(ids) })
}

// Replace atomically installs a validated, owned window. Existing IDs must belong
// to this editor's current window; empty IDs receive new identities. The operation
// records one transcript mutation before modifying memory. Native replay remains immutable.
func (e *ContextEditor) Replace(window ContextWindow) error {
	return e.apply(func() error {
		if len(window.ToolExposures()) > 0 {
			old := e.list.snapshot()
			known := map[MessageID]ToolExposure{}
			for _, exposure := range old.ToolExposures() {
				known[exposure.ID] = exposure
			}
			units, err := contextUnits(old.messages)
			if err != nil {
				return err
			}
			for _, unit := range units {
				for _, exposure := range unit.ToolExposures() {
					known[exposure.ID] = exposure
				}
			}
			for _, exposure := range window.ToolExposures() {
				if previous, ok := known[exposure.ID]; !ok || previous != exposure {
					return editError("invalid retained tool exposure %q", exposure.ID)
				}
			}
		}
		var next messageList
		for _, entry := range window.messages {
			if hasRuntimeEntry(entry) {
				old := e.list.nodes[entry.ID]
				if old == nil || !hasRuntimeEntry(old.value) || !entry.Message.Equal(old.value.Message) || entry.Runtime != old.value.Runtime ||
					entry.Kind != old.value.Kind && (!catalogKind(entry.Kind) || !catalogKind(old.value.Kind)) {
					return editError("invalid replacement of SDK runtime record %q", entry.ID)
				}
			}
			if entry.ID == "" {
				entry.ID = MessageID(identity.Opaque())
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

// UnitCursor returns a backward snapshot cursor over complete exchanges.
func (e *ContextEditor) UnitCursor() (c *UnitCursor, err error) {
	err = e.apply(func() error {
		var err error
		c, err = ownedUnitCursor(e.list.snapshot().messages)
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
