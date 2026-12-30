package sdk

import (
	"github.com/tfukaza/zenloop/sdk/work"
)

// Root returns the root of the host-owned agent tree.
func (a *Session) Root() *Session { return a.session.root }

// Agents returns snapshots of this session and its retained descendants.
func (a *Session) Agents() []AgentSnapshot {
	s := a.session
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []AgentSnapshot
	for _, child := range s.agents {
		if a.containsLocked(child) {
			out = append(out, child.Snapshot())
		}
	}
	return out
}

// Agent looks up a retained session in this subtree.
func (a *Session) Agent(id string) (*Session, bool) {
	s := a.session
	s.mu.Lock()
	defer s.mu.Unlock()
	child := s.agentIndex[id]
	if child == nil || !a.containsLocked(child) {
		return nil, false
	}
	return child, true
}

// Work looks up retained work belonging to this subtree.
func (a *Session) Work(id string) (work.Handle, bool) {
	s := a.session
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, h := range s.work {
		info := h.Snapshot()
		if info.ID == id && a.containsLocked(s.agentIndex[info.AgentID]) {
			return h, true
		}
	}
	return nil, false
}

func (a *Session) containsLocked(child *Session) bool {
	for child != nil {
		if child == a {
			return true
		}
		child = a.session.agentIndex[child.parentID]
	}
	return false
}
