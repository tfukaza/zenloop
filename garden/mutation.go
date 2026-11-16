package garden

import (
	"context"
	"fmt"
	"strings"

	wire "github.com/tfukaza/zenloop/internal/messagingwire"
	"github.com/tfukaza/zenloop/sdk/messaging"
)

// mutation stages one durable transition. Maps contain owned copies until commit;
// payload deltas are combined before zero-reference bodies are removed.
type mutation struct {
	server       *Server
	commands     [][]string
	agents       map[string]*agentState
	channels     map[messaging.QueueID]*channelState
	payloads     map[messaging.MessageID]*payloadState
	pending      map[string]*pendingState
	messages     map[messaging.QueueID]bool
	lifecycle    map[string]bool
	events       []messaging.Event
	count, bytes int
}

func (s *Server) change() *mutation {
	return &mutation{server: s, agents: make(map[string]*agentState), channels: make(map[messaging.QueueID]*channelState), payloads: make(map[messaging.MessageID]*payloadState), pending: make(map[string]*pendingState), messages: make(map[messaging.QueueID]bool), lifecycle: make(map[string]bool)}
}
func (m *mutation) agent(a *agentState) *agentState {
	if next, ok := m.agents[a.ID]; ok {
		return next
	}
	next := *a
	next.Reserved = append([]reservation(nil), a.Reserved...)
	m.agents[a.ID] = &next
	return &next
}
func (m *mutation) channel(c *channelState) *channelState {
	if next, ok := m.channels[c.ID]; ok {
		return next
	}
	next := *c
	next.Members = make(map[messaging.QueueID]bool, len(c.Members))
	for id := range c.Members {
		next.Members[id] = true
	}
	m.channels[c.ID] = &next
	return &next
}
func (m *mutation) intent(p *pendingState) *pendingState {
	if next, ok := m.pending[p.Token]; ok {
		return next
	}
	next := *p
	m.pending[p.Token] = &next
	return &next
}
func (m *mutation) payload(id messaging.MessageID) (*payloadState, error) {
	if next, ok := m.payloads[id]; ok {
		if next == nil {
			return nil, fmt.Errorf("payload removed within transition")
		}
		return next, nil
	}
	old := m.server.store.payloads[id]
	if old == nil {
		return nil, fmt.Errorf("missing payload %s", id)
	}
	next := *old
	m.payloads[id] = &next
	return &next, nil
}
func (m *mutation) pin(ids []messaging.MessageID, delta int) error {
	for _, id := range ids {
		p, err := m.payload(id)
		if err != nil {
			return err
		}
		p.Pins += delta
	}
	return nil
}
func (m *mutation) removeRef(a *agentState, r reservation, deleteEntry bool) error {
	p, err := m.payload(r.Message)
	if err != nil {
		return err
	}
	p.Deliveries--
	next := m.agent(a)
	next.Count--
	next.Bytes -= r.Bytes
	m.count--
	m.bytes -= r.Bytes
	if deleteEntry {
		m.commands = append(m.commands, []string{"XDEL", m.server.store.stream(a, r.Lane), r.ID})
	}
	return nil
}
func (m *mutation) wakeChannel(id messaging.QueueID) {
	for _, p := range m.server.store.pending {
		if p.Queue == id {
			m.lifecycle[p.Client] = true
		}
	}
}
func (m *mutation) wakeMembers(c *channelState) {
	for inbox := range c.Members {
		if a := m.server.store.inboxes[inbox]; a != nil {
			m.messages[a.Inbox] = true
		}
	}
}
func (m *mutation) reopen(p *pendingState) {
	c := m.server.store.channels[p.Queue]
	if staged, ok := m.channels[p.Queue]; ok {
		c = staged
	}
	if c != nil && c.Closing == p.Token {
		next := m.channel(c)
		next.Closing = ""
		m.wakeMembers(c)
		m.events = append(m.events, messaging.Event{Kind: messaging.QueueReopened, Operation: messaging.DeleteQueueOperation, AgentID: string(p.AgentID), Queue: p.Queue})
	}
}
func (m *mutation) removeAgent(ctx context.Context, a *agentState) error {
	st := m.server.store
	refs, err := st.allRefs(ctx, a)
	if err != nil {
		return err
	}
	for _, r := range refs {
		if err = m.removeRef(a, r, false); err != nil {
			return err
		}
		m.wakeChannel(r.Queue)
	}
	for _, c := range st.channels {
		if c.Members[a.Inbox] {
			delete(m.channel(c).Members, a.Inbox)
		}
	}
	for _, p := range st.pending {
		if p.Inbox == a.Inbox {
			m.reopen(p)
			next := m.intent(p)
			next.Failure = wire.Failure(messaging.ErrUnregistered)
			m.lifecycle[p.Client] = true
		}
	}
	m.commands = append(m.commands, []string{"DEL", st.stream(a, 0), st.stream(a, 1)})
	m.agents[a.ID] = nil
	return nil
}
func (m *mutation) dropChannel(ctx context.Context, c *channelState, only *agentState) (int, int, error) {
	count, bytes := 0, 0
	for inbox := range c.Members {
		a := m.server.store.inboxes[inbox]
		if a == nil || only != nil && a != only {
			continue
		}
		refs, err := m.server.store.allRefs(ctx, a)
		if err != nil {
			return 0, 0, err
		}
		for _, r := range refs {
			if r.Queue != c.ID {
				continue
			}
			if err = m.removeRef(a, r, true); err != nil {
				return 0, 0, err
			}
			count++
			bytes += r.Bytes
		}
		m.messages[a.Inbox] = true
	}
	return count, bytes, nil
}
func (m *mutation) prepare() error {
	st := m.server.store
	if st.count+m.count < 0 || st.bytes+m.bytes < 0 {
		return fmt.Errorf("negative pending accounting")
	}
	for id, a := range m.agents {
		if a != nil && (a.Count < 0 || a.Bytes < 0) {
			return fmt.Errorf("negative inbox accounting")
		}
		if a == nil {
			m.commands = append(m.commands, []string{"HDEL", st.prefix + "agents", st.agentField(id)})
		} else {
			m.commands = append(m.commands, st.saveAgent(a))
		}
	}
	for id, c := range m.channels {
		if c == nil {
			m.commands = append(m.commands, []string{"HDEL", st.prefix + "channels", string(id)}, []string{"HDEL", st.prefix + "closing", string(id)})
		} else {
			m.commands = append(m.commands, st.save("channels", string(id), c))
			if c.Closing != "" {
				m.commands = append(m.commands, []string{"HSET", st.prefix + "closing", string(id), c.Closing})
			} else {
				m.commands = append(m.commands, []string{"HDEL", st.prefix + "closing", string(id)})
			}
		}
	}
	for id, p := range m.payloads {
		if p.Deliveries < 0 || p.Pins < 0 {
			return fmt.Errorf("negative payload reference count")
		}
		if p.Deliveries == 0 && p.Pins == 0 {
			m.payloads[id] = nil
			m.commands = append(m.commands, []string{"HDEL", st.prefix + "payloads", string(id)}, []string{"HDEL", st.prefix + "bodies", string(id)})
		} else {
			m.commands = append(m.commands, st.save("payloads", string(id), p))
		}
	}
	for token, p := range m.pending {
		if p == nil {
			m.commands = append(m.commands, []string{"HDEL", st.prefix + "pending", token})
		} else {
			m.commands = append(m.commands, st.save("pending", token, p))
		}
	}
	return nil
}
func (m *mutation) apply() {
	st := m.server.store
	for id, a := range m.agents {
		old := st.agents[id]
		if a == nil {
			if old != nil {
				if client := st.clients[old.Client]; client != nil {
					delete(client.Runtime.inboxes, old.Inbox)
				}
				delete(st.inboxes, old.Inbox)
			}
			delete(st.agents, id)
		} else if old != nil {
			*old = *a
		} else {
			st.agents[id] = a
			st.inboxes[a.Inbox] = a
		}
	}
	for id, c := range m.channels {
		old := st.channels[id]
		if c == nil {
			if old != nil {
				delete(st.names, old.Name)
			}
			delete(st.channels, id)
		} else if old != nil {
			*old = *c
		} else {
			st.channels[id] = c
			st.names[c.Name] = c
		}
	}
	for id, p := range m.payloads {
		if p == nil {
			delete(st.payloads, id)
		} else {
			st.payloads[id] = p
		}
	}
	for id, p := range m.pending {
		if p == nil {
			delete(st.pending, id)
		} else {
			st.pending[id] = p
		}
	}
	st.count += m.count
	st.bytes += m.bytes
	for inbox := range m.messages {
		m.server.wakeLocked(inbox)
	}
	for client := range m.lifecycle {
		m.server.lifecycleLocked(client)
	}
}

// reserveIDs stages durable counter advances alongside the operation's response.
// The generator may burn numbers before commit; a failed commit fences the server.
func (m *mutation) reserveIDs(count int) ([]string, error) {
	ids, err := m.server.store.ids.Reserve(count)
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		split := strings.LastIndexByte(id, '-')
		m.commands = append(m.commands, []string{"HSET", m.server.store.prefix + "wordids", id[:split], id[split+1:]})
	}
	return ids, nil
}
