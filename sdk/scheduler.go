package sdk

import (
	"context"
	"errors"
	"time"

	"github.com/tfukaza/zenloop/sdk/tracing"
)

func (s *sessionRuntime) schedule() {
	defer s.workers.Done()
	var tick <-chan time.Time
	if after := s.hibernation.IdleTimeout; after > 0 {
		ticker := time.NewTicker(max(time.Millisecond, min(after/2, time.Second)))
		defer ticker.Stop()
		tick = ticker.C
	}
	for {
		select {
		case <-s.ctx.Done():
			s.signalIdleChange()
			return
		case now := <-tick:
			s.hibernateIdle(now)
			continue
		case <-s.wake:
		}
		s.mu.Lock()
		agents := append([]*Session(nil), s.agents...)
		s.mu.Unlock()
		for _, a := range agents {
			s.scheduleAgent(a)
		}
	}
}

func (s *sessionRuntime) scheduleAgent(a *Session) {
	s.mu.Lock()
	a.mu.Lock()
	inboxPending := a.inboxCanWakeLocked()
	eligible := !a.reservedLocked() && a.schedulableLocked(s.subagentCapacityLocked(a))
	if eligible {
		a.scheduling = true
		a.workers.Add(1)
		s.workers.Add(1)
	}
	a.mu.Unlock()
	s.mu.Unlock()
	if !eligible {
		return
	}
	go s.deliverScheduled(a, inboxPending)
}

// subagentCapacityLocked reports whether the agent may start a task under the
// subagent limit, which the root is not counted against. runtime.mu is held.
func (s *sessionRuntime) subagentCapacityLocked(a *Session) bool {
	return a.parentID == "" || s.runningSubagents < s.workLimits.MaxSubagentTasks
}

// queuedLocked reports whether anything waits for the agent: a continuation,
// submitted operations, completions to record, or unread inbox messages.
// agent.mu is held.
func (a *Session) queuedLocked() bool {
	return a.continuation || len(a.pending) != 0 || a.recordableLocked() || a.inboxCanWakeLocked()
}

// recordableLocked reports whether completions wait to be recorded and the last
// attempt to record them did not fail. agent.mu is held.
func (a *Session) recordableLocked() bool { return len(a.completions) != 0 && !a.unrecordable }

// startedLocked reports whether the agent may be given work of its own. The
// root always may; a child may once its first task was admitted. agent.mu is held.
func (a *Session) startedLocked() bool { return a.started || a.parentID == "" }

// resumableLocked reports whether the agent may run tasks on its own: it has
// started, has not failed, and was not stopped by a task cancellation.
// agent.mu is held.
func (a *Session) resumableLocked() bool {
	return a.startedLocked() && !a.failed && !a.suppressResume
}

// schedulableLocked is the one answer to "does the scheduler have something it
// can do for this agent now". The scheduler reserves an agent only when it is
// true, and an idle wait keeps waiting while it is true for any agent it covers.
// capacity is whether the agent may start a task. agent.mu is held.
//
// Configuration that heads the queue is applied to any healthy agent, started
// or not. Queued input reaches a resumable agent with capacity, where it is
// either started or rejected. Completions are recorded for any started agent,
// and unread messages and continuations wake a resumable one; those three need
// a valid conversation to make progress.
func (a *Session) schedulableLocked(capacity bool) bool {
	if a.lifecycleErrorLocked(agentFirst) != nil || !a.queuedLocked() {
		return false
	}
	configurationFirst := a.configurationFirstLocked()
	if !a.startedLocked() && !configurationFirst {
		return false
	}
	if configurationFirst && !a.failed {
		return true
	}
	runnable := a.resumableLocked() && capacity
	if runnable && len(a.pending) > 0 {
		return true
	}
	appends := a.recordableLocked() || runnable && (a.inboxCanWakeLocked() || a.continuation)
	return appends && a.history.validate() == nil
}

// deliverScheduled owns the agent reservation and joins both owner lifetimes.
func (s *sessionRuntime) deliverScheduled(a *Session, inboxPending bool) {
	defer s.workers.Done()
	defer a.workers.Done()
	if err := a.wake(a.ctx); err != nil {
		a.mu.Lock()
		a.scheduling = false
		a.mu.Unlock()
		s.signalIdleChange()
		return
	}
	idleUpdates, idleErr := a.applyIdleUpdates(a.ctx)
	if err := idleErr; err != nil {
		a.mu.Lock()
		a.failed = true
		a.rejectPending(err)
		a.mu.Unlock()
	}
	// The scheduling reservation excludes tasks and context editors during delivery.
	a.mu.Lock()
	historyErr := a.history.validate()
	valid := historyErr == nil
	// A configuration update may bring an unstarted child here; its results wait for its first task.
	record := a.recordableLocked() && a.startedLocked() && valid
	runnable := a.lifecycleErrorLocked(agentFirst) == nil && a.resumableLocked() && valid
	localWork := len(a.pending) > 0 || a.continuation || a.recordableLocked()
	checkInbox := inboxPending && runnable && !localWork
	a.mu.Unlock()
	completed := false
	if record {
		var err error
		completed, err = a.drainCompletions(a.ctx)
		if err != nil {
			a.mu.Lock()
			a.failed = true
			// The sink or transcript that refused the record refuses it again; only
			// this agent's own shutdown is worth another attempt, made at teardown.
			a.unrecordable = a.ctx.Err() == nil
			a.rejectPending(a.interruptionLocked())
			a.mu.Unlock()
		}
	}
	delivered := 0
	if checkInbox {
		var err error
		delivered, err = a.deliverBatch(a.ctx, "", IdleWakeupDelivery, false)
		if err != nil && a.ctx.Err() == nil {
			if a.session.tracing != nil {
				a.emitWorkEvent(a.ctx, "", diagnosticEvent{Kind: tracing.EventSchedulingFailed, Err: err})
			}
		}
	}
	s.mu.Lock()
	capacity := s.subagentCapacityLocked(a)
	s.mu.Unlock()
	a.mu.Lock()
	if completed || delivered > 0 {
		historyErr = a.history.validate()
		valid = historyErr == nil
	}
	hasInput := false
	for _, p := range a.pending {
		if p.operation.Update == nil && p.operation.reload == nil {
			hasInput = true
			break
		}
	}
	needTask := a.lifecycleErrorLocked(agentFirst) == nil && a.resumableLocked() && !a.configurationFirstLocked() && (completed || delivered > 0 || hasInput || a.continuation)
	a.mu.Unlock()
	var taskID string
	var allocationErr error
	if needTask && capacity && valid {
		taskID, allocationErr = s.NewID(a.ctx, "task")
	}
	s.mu.Lock()
	a.mu.Lock()
	a.scheduling = false
	open := a.lifecycleErrorLocked(agentFirst) == nil
	if allocationErr != nil && open {
		a.failed = true
		a.rejectPending(allocationErr)
	}
	if completed || delivered > 0 {
		a.continuation = true
	}
	if taskID != "" && open && a.resumableLocked() && (len(a.pending) > 0 || a.continuation) {
		if _, err := s.startTaskLocked(a, nil, "", taskID, nil); err != nil {
			a.failed = true
			a.rejectPending(err)
		}
	}
	if needTask && historyErr != nil {
		a.rejectPending(historyErr)
	}
	retry := !a.reservedLocked() && a.schedulableLocked(s.subagentCapacityLocked(a))
	a.mu.Unlock()
	s.mu.Unlock()
	for _, p := range idleUpdates {
		close(p.handle.done)
	}
	if allocationErr != nil && a.ctx.Err() == nil {
		if a.session.tracing != nil {
			a.emitWorkEvent(a.ctx, "", diagnosticEvent{Kind: tracing.EventSchedulingFailed, Err: allocationErr})
		}
	}
	if retry {
		s.signal()
	} else {
		s.signalIdleChange()
	}
}

func (s *sessionRuntime) signal() {
	s.signalIdleChange()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *sessionRuntime) signalIdleChange() {
	s.notifyObservers()
	s.noticeMu.Lock()
	close(s.changed)
	s.changed = make(chan struct{})
	s.noticeMu.Unlock()
}

// WaitIdle waits for current tasks, tools, and deliverable subtree operations.
func (a *Session) WaitIdle(ctx context.Context) error {
	if ctx == nil {
		return errNilContext
	}
	s := a.session
	for {
		s.noticeMu.Lock()
		changed := s.changed
		s.noticeMu.Unlock()
		s.mu.Lock()
		busy := false
		var wakeErr error
		for _, child := range s.agents {
			if !a.containsLocked(child) {
				continue
			}
			child.mu.Lock()
			// An idle wait keeps waiting for work that only lacks a free subagent slot.
			const assumeCapacity = true
			ending := child.teardown.Ending()
			waiting := child.reservedLocked() || child.schedulableLocked(assumeCapacity)
			// A failed wake matters only while it keeps live work from being served.
			if waiting && !ending && child.sleeping && child.waking == nil && !child.scheduling && child.residencyErr != nil {
				wakeErr = errors.Join(wakeErr, child.residencyErr)
			}
			busy = busy || waiting || ending
			child.mu.Unlock()
		}
		for _, h := range s.work {
			info := h.Snapshot()
			if a.containsLocked(s.agentIndex[info.AgentID]) {
				select {
				case <-h.Done():
				default:
					busy = true
				}
			}
		}
		// Children being initialized are not in the roster yet; the count is session-wide.
		if a == s.root {
			busy = busy || s.initializing > 0
		}
		deletionErr := a.subtreeDeletion.join()
		s.mu.Unlock()
		if wakeErr != nil {
			return errors.Join(wakeErr, deletionErr)
		}
		if !busy {
			return deletionErr
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-changed:
		}
	}
}
