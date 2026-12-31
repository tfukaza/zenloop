package sdk

import (
	"context"
	"fmt"
	"time"

	"github.com/tfukaza/zenloop/sdk/internal/lifecycle"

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
	if !s.closed && s.childrenPending.Pending() == 0 {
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
	if a.conversation.sleeping {
		return false
	}
	if a.lifecycleErrorLocked(agentFirst) != nil || a.state == lifecycle.Failed || a.state == lifecycle.Stopped || a.reservedLocked() ||
		a.queuedLocked() || len(a.conversation.history.nodes) == 0 {
		a.conversation.idleSince = time.Time{}
		return false
	}
	for _, item := range a.runtime.work {
		info := item.Snapshot()
		if info.Status == work.Running && (info.AgentID == a.id || info.InvokedByAgentID == a.id) {
			a.conversation.idleSince = time.Time{}
			return false
		}
	}
	if a.conversation.idleSince.IsZero() {
		a.conversation.idleSince = now
		return false
	}
	if now.Sub(a.conversation.idleSince) < a.runtime.hibernation.IdleTimeout || a.conversation.history.validate() != nil {
		return false
	}
	if err := a.commitAgentLocked(); err != nil {
		changed := a.conversation.residencyErr == nil
		a.conversation.residencyErr = err
		return changed
	}
	a.conversation.history = messageList{}
	a.definition.turnBase, a.definition.turnPrepared, a.conversation.observation = nil, nil, nil
	a.conversation.sleeping = true
	return true
}

func (a *Session) readHibernated(ctx context.Context) (messageList, error) {
	defer a.beginActivity(AgentActivityReadingContext)()
	var history messageList
	messages, err := a.runtime.hibernation.ReadContext(ctx, a.runtime.id, a.id)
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
	s := a.runtime
	if s.hibernation.IdleTimeout == 0 {
		return nil
	}
	s.mu.Lock()
	a.mu.Lock()
	a.conversation.idleSince = time.Time{}
	if !a.conversation.sleeping {
		a.mu.Unlock()
		s.mu.Unlock()
		return nil
	}
	if err := a.lifecycleErrorLocked(agentFirst); err != nil {
		a.mu.Unlock()
		s.mu.Unlock()
		return err
	}
	attempt := a.conversation.waking
	if attempt == nil {
		attempt = &wakeAttempt{done: make(chan struct{})}
		a.conversation.waking = attempt
		a.lifetime.InFlight.Add(1)
		s.inFlightWork.Add(1)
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
	defer a.lifetime.InFlight.Done()
	defer a.runtime.inFlightWork.Done()
	history, err := a.readHibernated(a.lifetime.Context)

	a.mu.Lock()
	// An ended agent stays cold and reports its ending, whatever the read returned.
	if ended := a.lifecycleErrorLocked(agentFirst); ended != nil {
		err = ended
	} else {
		a.conversation.residencyErr = err
		if err == nil {
			a.conversation.history = history
			a.conversation.sleeping = false
		}
	}
	a.conversation.waking = nil
	attempt.err = err
	close(attempt.done)
	a.mu.Unlock()
	a.runtime.signalIdleChange()
}
