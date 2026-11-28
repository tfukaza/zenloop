package sdk

import (
	"context"
	"fmt"
	"time"

	"github.com/tfukaza/zenloop/sdk/work"
)

// HibernationConfig lets a durable host unload and later read committed context.
// A cold wake rebuilds the conversation and starts a fresh request cache.
// ReadContext must honor cancellation and must not call into the session.
// Reads may overlap one another and checkpoint writes.
type HibernationConfig struct {
	IdleTimeout time.Duration
	ReadContext func(context.Context, string, string) ([]CheckpointMessage, error)
}

func (s *sessionRuntime) hibernateIdle(now time.Time) {
	s.mu.Lock()
	changed := false
	if !s.closed && s.initializing == 0 {
		for _, a := range s.agents {
			a.mu.Lock()
			changed = a.hibernateLocked(now) || changed
			a.mu.Unlock()
		}
	}
	s.mu.Unlock()
	if changed {
		s.signalIdleChange()
	}
}

// Call with the runtime and agent locks held. Checkpoint publication comes
// before discarding any state and before exposing the new residency.
func (a *Session) hibernateLocked(now time.Time) bool {
	if a.sleeping {
		return false
	}
	if a.closed || a.deleting || a.failed || a.suppressResume || a.active != nil || a.editing != nil ||
		a.scheduling || a.continuation || len(a.pending) != 0 || len(a.completions) != 0 ||
		a.inboxCanWakeLocked() || len(a.history.nodes) == 0 {
		a.idleSince = time.Time{}
		return false
	}
	for _, item := range a.session.work {
		info := item.Snapshot()
		if info.Status == work.Running && (info.AgentID == a.id || info.InvokedByAgentID == a.id) {
			a.idleSince = time.Time{}
			return false
		}
	}
	if a.idleSince.IsZero() {
		a.idleSince = now
		return false
	}
	if now.Sub(a.idleSince) < a.session.hibernation.IdleTimeout || a.history.validate() != nil {
		return false
	}
	if err := a.commitAgentLocked(); err != nil {
		changed := a.residencyErr == nil
		a.residencyErr = err
		return changed
	}
	a.history = messageList{}
	a.turnBase, a.turnPrepared, a.observation = nil, nil, nil
	a.sleeping = true
	return true
}

func (a *Session) readHibernated(ctx context.Context) (messageList, error) {
	var history messageList
	messages, err := a.session.hibernation.ReadContext(ctx, a.session.id, a.id)
	if err != nil {
		return history, fmt.Errorf("read hibernated agent %q: %w", a.id, err)
	}
	for _, packet := range messages {
		if packet.ID == "" || history.nodes[packet.ID] != nil {
			return messageList{}, fmt.Errorf("hibernated agent %q has invalid message identity", a.id)
		}
		history.appendEntry(ContextMessage(packet))
	}
	return history, history.validate()
}

type wakeAttempt struct {
	done chan struct{}
	err  error
}

// wake coordinates one disk read without holding either admission lock.
func (a *Session) wake(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s := a.session
	if s.hibernation.IdleTimeout == 0 {
		return nil
	}
	s.mu.Lock()
	a.mu.Lock()
	a.idleSince = time.Time{}
	if !a.sleeping {
		a.mu.Unlock()
		s.mu.Unlock()
		return nil
	}
	if s.closed || a.closed || a.deleting || a.ctx.Err() != nil {
		a.mu.Unlock()
		s.mu.Unlock()
		return ErrSessionClosed
	}
	attempt := a.waking
	if attempt == nil {
		attempt = &wakeAttempt{done: make(chan struct{})}
		a.waking = attempt
		a.workers.Add(1)
		s.workers.Add(1)
		go a.restoreHibernated(attempt)
	}
	a.mu.Unlock()
	s.mu.Unlock()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-attempt.done:
		return attempt.err
	}
}

func (a *Session) restoreHibernated(attempt *wakeAttempt) {
	defer a.workers.Done()
	defer a.session.workers.Done()
	history, err := a.readHibernated(a.ctx)

	a.mu.Lock()
	if err == nil && (a.closed || a.deleting || a.ctx.Err() != nil) {
		err = ErrSessionClosed
	}
	a.residencyErr = err
	if err == nil {
		a.history = history
		a.sleeping = false
	}
	a.waking = nil
	attempt.err = err
	close(attempt.done)
	a.mu.Unlock()
	a.session.signalIdleChange()
}
