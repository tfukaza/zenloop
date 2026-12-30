package sdk

import (
	"context"
	"errors"
	"os"
	"slices"

	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tracing"
)

// Cancel requests cancellation of all work and permanently closes admission.
// Retained agents and tasks remain inspectable. It does not wait for cleanup.
func (s *sessionRuntime) Cancel() {
	s.mu.Lock()
	s.cancelLocked()
	s.mu.Unlock()
	s.signal()
}

// cancelLocked fences admission for every agent and starts the shared cleanup,
// once. runtime.mu is held.
func (s *sessionRuntime) cancelLocked() {
	if s.closed {
		return
	}
	s.closed = true
	s.cancel()
	s.endSubtreeLocked(s.root, false)
	go s.finishShutdown()
}

// closedLocked reports whether the session admits nothing more: it was closed,
// or its backend context ended and the close is about to run. runtime.mu is held.
func (s *sessionRuntime) closedLocked() bool { return s.closed || s.ctx.Err() != nil }

// finishShutdown releases what the agents share once every agent has ended.
func (s *sessionRuntime) finishShutdown() {
	<-s.root.teardownDone
	s.workers.Wait()
	s.mu.Lock()
	cleanupErr := s.root.subtreeCleanup.join()
	s.mu.Unlock()
	// The sink fails once and stays failed, so an agent may already have reported it.
	checkpointErr := s.checkpointFailure()
	if checkpointErr != nil && errors.Is(cleanupErr, checkpointErr) {
		checkpointErr = nil
	}
	s.shutdownErr = errors.Join(cleanupErr, s.files.Close(), checkpointErr)
	s.trace.End()
	s.closeObservers()
	close(s.done)
	s.signalIdleChange()
}

// endSubtreeLocked closes admission for root and its retained descendants and
// starts the teardown of each one that is not already ending. A deletion takes
// over an agent that is only closed; a close leaves a deleting agent alone.
// runtime.mu is held, which also keeps new children out of the subtree.
func (s *sessionRuntime) endSubtreeLocked(root *Session, remove bool) {
	children := make(map[string][]*Session)
	for _, a := range s.agents {
		children[a.parentID] = append(children[a.parentID], a)
	}
	subtree := []*Session{root}
	for i := 0; i < len(subtree); i++ {
		subtree = append(subtree, children[subtree[i].id]...)
	}
	outcomes := make(teardownOutcomes)
	for _, a := range subtree {
		a.mu.Lock()
		if a.deleting || (a.closed && !remove) {
			a.mu.Unlock()
			continue
		}
		s.workers.Add(1)
		if remove {
			closing := a.closed
			a.deleting = true
			a.recordCleanupLocked(a.commitAgentLocked(), true)
			a.rejectPending(ErrAgentDeleted)
			a.cancel()
			go a.removeAfterTeardown(outcomes, closing, children[a.id])
		} else {
			a.closed = true
			a.rejectPending(ErrSessionClosed)
			a.cancel()
			go a.closeAfterTeardown(outcomes, children[a.id])
		}
		a.mu.Unlock()
	}
}

// teardownOutcomes holds the span failures of the agents that one Close,
// Cancel, or Delete ends, so that a parent's span reports the failures of the
// descendants ended with it. runtime.mu guards it.
type teardownOutcomes map[*Session]cleanupErrors

// settleLocked records and returns a's span failure: its own cleanup errors and
// those of its children ended by the same teardown. Each child must have
// settled first. runtime.mu is held.
func (t teardownOutcomes) settleLocked(a *Session, children []*Session, errs ...error) error {
	var failures cleanupErrors
	failures.add(errs...)
	for _, child := range children {
		failures.add(t[child]...)
	}
	t[a] = failures
	return failures.join()
}

// closeAfterTeardown ends a closed agent: it joins the agent's own work and its
// children, releases its resources, and publishes that the agent has ended.
func (a *Session) closeAfterTeardown(outcomes teardownOutcomes, children []*Session) {
	s := a.session
	defer s.workers.Done()
	a.workers.Wait()
	for _, child := range children {
		<-child.teardownDone
	}
	err := a.release(true)
	s.mu.Lock()
	spanErr := outcomes.settleLocked(a, children, err)
	a.recordCleanupLocked(err, false)
	s.mu.Unlock()
	a.span.End(tracing.Result{Outcome: tracing.Outcome(spanErr)})
	close(a.teardownDone)
	s.signal()
}

// removeAfterTeardown ends a deleted agent the same way and then discards it.
// When a close already owns the agent, the close finishes the teardown first.
func (a *Session) removeAfterTeardown(outcomes teardownOutcomes, closing bool, children []*Session) {
	s := a.session
	defer s.workers.Done()
	a.workers.Wait()
	if closing {
		<-a.teardownDone
	}
	var childErrs cleanupErrors
	for _, child := range children {
		<-child.deleted
		child.mu.Lock()
		childErrs.add(child.deleteErr...)
		child.mu.Unlock()
	}
	err := errors.Join(a.release(false), a.removeTranscript())
	s.mu.Lock()
	// deleteErr reports every child's deletion, as Delete returns it; the span
	// counts only children ended by this teardown, which outcomes holds.
	a.mu.Lock()
	checkpointErr := a.discardStateLocked()
	a.deleteErr.add(err, checkpointErr)
	a.deleteErr.add(childErrs...)
	a.recordCleanupLocked(err, true)
	a.recordCleanupLocked(checkpointErr, true)
	spanErr := outcomes.settleLocked(a, children, err, checkpointErr)
	delete(s.agentIndex, a.id)
	s.agents = slices.DeleteFunc(s.agents, func(other *Session) bool { return other == a })
	a.mu.Unlock()
	s.mu.Unlock()
	// A close that owned the agent has already ended its span.
	a.span.End(tracing.Result{Outcome: tracing.Outcome(spanErr)})
	close(a.deleted)
	if !closing {
		close(a.teardownDone)
	}
	s.signal()
}

// discardStateLocked checkpoints the deleted status and drops what a deleted
// agent no longer needs; its identity and task handles stay inspectable.
// runtime.mu and agent.mu are held.
func (a *Session) discardStateLocked() error {
	var err error
	if a.session.checkpoint != nil {
		agent := a.agentCheckpointLocked()
		agent.Status = AgentDeleted
		err = a.session.commitCheckpoint(Checkpoint{Agent: &agent})
	}
	emptyTools, _ := tool.NewRegistry(nil)
	a.preparedDefinition = &preparedDefinition{name: a.name, description: a.description, tools: emptyTools}
	a.turnBase, a.turnPrepared = nil, nil
	a.history = messageList{}
	a.sleeping = false
	a.residencyErr = nil
	a.observation = nil
	a.liveNotices = nil
	a.tasks, a.invoked, a.completions = nil, nil, nil
	a.transcript = nil
	a.continuation = false
	return err
}

// release gives up the agent's broker registration and transcript exactly once
// and returns what failed. An agent that keeps its conversation first records
// the outcomes of the work that ended with it.
func (a *Session) release(record bool) error {
	a.mu.Lock()
	if a.released {
		a.mu.Unlock()
		return nil
	}
	a.released = true
	inbox, valid := a.inbox, a.history.validate() == nil
	a.mu.Unlock()
	cleanupCtx := context.WithoutCancel(a.ctx)
	var err error
	if inbox != nil {
		err = a.session.unregisterAgent(cleanupCtx, a.id)
	}
	if record && valid {
		_, drainErr := a.drainCompletions(cleanupCtx)
		err = errors.Join(err, drainErr)
	}
	a.mu.Lock()
	err = errors.Join(err, a.closeTranscript())
	a.inbox = nil
	a.mu.Unlock()
	return err
}

func (a *Session) removeTranscript() error {
	a.mu.Lock()
	log := a.transcript
	a.mu.Unlock()
	if log == nil {
		return nil
	}
	if err := os.Remove(log.path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// discard releases an agent that was never published. Its failures are not reported.
func (a *Session) discard() {
	a.cancel()
	_ = a.release(false)
	_ = a.removeTranscript()
	a.span.End(tracing.Result{Outcome: tracing.OutcomeError})
}

// cleanupErrors lists distinct cleanup failures. A failure is listed once even
// when several steps return it, as every commit does after the checkpoint sink
// has failed.
type cleanupErrors []error

func (e *cleanupErrors) add(errs ...error) {
	for _, err := range errs {
		if err != nil && !slices.ContainsFunc(*e, func(listed error) bool { return errors.Is(listed, err) }) {
			*e = append(*e, err)
		}
	}
}

func (e cleanupErrors) join() error { return errors.Join(e...) }

// recordCleanupLocked adds one cleanup failure to this agent and each of its
// ancestors, so every waiter it reaches reports it once. A deletion failure is
// also what idle and result waits report. runtime.mu is held.
func (a *Session) recordCleanupLocked(err error, deletion bool) {
	for node := a; node != nil; node = a.session.agentIndex[node.parentID] {
		node.subtreeCleanup.add(err)
		if deletion {
			node.subtreeDeletion.add(err)
		}
	}
}

// fenceOrder selects which reason an ended agent reports first.
type fenceOrder bool

const (
	// agentFirst is for work admitted on the agent: a deleted agent says so even
	// when its deletion also closed the session.
	agentFirst fenceOrder = false
	// sessionFirst is for session-scoped admission, which reports the closed
	// session before the deleted agent.
	sessionFirst fenceOrder = true
)

// lifecycleErrorLocked reports why the agent admits nothing more, or nil while it
// is open. agent.mu is held. Closing and deleting cancel the agent's context in
// the critical section that fences it, so a canceled context is evidence that
// needs no runtime.mu. The backend context can also end on its own, a moment
// before the close it triggers sets closed; reporting the session closed in
// that moment is early but never wrong.
func (a *Session) lifecycleErrorLocked(order fenceOrder) error {
	sessionClosed := a.session.ctx.Err() != nil
	switch {
	case order == sessionFirst && sessionClosed:
		return ErrSessionClosed
	case a.deleting:
		return ErrAgentDeleted
	case sessionClosed || a.closed || a.ctx.Err() != nil:
		return ErrSessionClosed
	}
	return nil
}

func (a *Session) lifecycleError(order fenceOrder) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.lifecycleErrorLocked(order)
}

// endingLocked reports whether the agent's teardown has started and not finished.
// agent.mu is held.
func (a *Session) endingLocked() bool {
	finished := a.teardownDone
	if a.deleting {
		finished = a.deleted
	} else if !a.closed {
		return false
	}
	select {
	case <-finished:
		return false
	default:
		return true
	}
}

// Closed reports whether this session has closed admission.
func (a *Session) Closed() bool { return a.lifecycleError(agentFirst) != nil }

// Cancel permanently closes admission for this subtree without waiting.
func (a *Session) Cancel() {
	s := a.session
	s.mu.Lock()
	if a == s.root {
		s.cancelLocked()
	} else {
		s.endSubtreeLocked(a, false)
	}
	s.mu.Unlock()
	s.signal()
}

// Done closes once subtree shutdown completes.
func (a *Session) Done() <-chan struct{} { return a.closeDone }

// WaitClosed waits for shutdown and retained cleanup errors without canceling work.
// Its context limits this waiter only, and repeated waits return the same cleanup
// error. Done closes at the same shutdown boundary. For the root, shutdown is the
// session's: root deletion, Cancel, Close, or backend cancellation ends it, and
// the error includes the shared resources. Task results stay on Task.Wait.
func (a *Session) WaitClosed(ctx context.Context) error {
	if ctx == nil {
		return errNilContext
	}
	select {
	case <-a.closeDone:
	default:
		select {
		case <-a.closeDone:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	s := a.session
	if a == s.root {
		return s.shutdownErr
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return a.subtreeCleanup.join()
}

// Close permanently closes admission and joins shutdown of this subtree.
// It retains conversations and task records. Closing the root also releases shared
// runtime resources; closing a child leaves its parent and siblings alive.
// The context limits waiting only; cleanup continues after a timeout.
func (a *Session) Close(ctx context.Context) error {
	if ctx == nil {
		return errNilContext
	}
	a.Cancel()
	return a.WaitClosed(ctx)
}

// Delete permanently removes this agent and its descendants, including their
// conversations and transcript files. Workspace artifacts and issued result
// handles are preserved. The context limits waiting only; deletion continues
// after a timeout. Repeated calls join the same cleanup. Do not call Delete
// synchronously from a callback or tool belonging to the deleted subtree.
func (a *Session) Delete(ctx context.Context) error {
	if ctx == nil {
		return errNilContext
	}
	s := a.session
	s.mu.Lock()
	a.mu.Lock()
	started := a.deleting
	a.mu.Unlock()
	if !started {
		if s.closedLocked() {
			s.mu.Unlock()
			return ErrSessionClosed
		}
		s.deleteAgentLocked(a)
	}
	s.mu.Unlock()
	s.signal()
	select {
	case <-a.deleted:
	default:
		select {
		case <-a.deleted:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.deleteErr.join()
}

// deleteAgentLocked fences the entire published subtree before starting cleanup.
// Deleting the root also ends the session. runtime.mu protects graph membership
// and all worker admissions.
func (s *sessionRuntime) deleteAgentLocked(root *Session) {
	s.endSubtreeLocked(root, true)
	if root == s.root {
		s.cancelLocked()
	}
}

func (s *sessionRuntime) unregisterAgent(ctx context.Context, id string) error {
	err := s.broker.Unregister(ctx, id)
	if errors.Is(err, messaging.ErrUnregistered) || errors.Is(err, messaging.ErrClosed) {
		return nil
	}
	return err
}
