package sdk

import (
	"github.com/tfukaza/zenloop/sdk/model"
)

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
	switch m.Message.Role() {
	case model.User, model.Developer:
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
