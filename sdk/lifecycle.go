package sdk

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"slices"

	"github.com/tfukaza/zenloop/sdk/internal/background"
	"github.com/tfukaza/zenloop/sdk/internal/lifecycle"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tracing"
	"github.com/tfukaza/zenloop/sdk/work"
)

// agentCleanup holds errors and coordination for this agent's teardown.
type agentCleanup struct {
	errors   cleanupErrors
	deletion *agentDeletion
}

// Cancel requests cancellation of all work and permanently closes admission.
// Retained sessions remain inspectable. It does not wait for cleanup.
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
	s.endSubtreeLocked(s.root, false)
	s.cancel()
	go s.finishShutdown()
}

// closedLocked reports whether the session admits nothing more: it was closed,
// or its backend context ended and the close is about to run. runtime.mu is held.
func (s *sessionRuntime) closedLocked() bool { return s.closed || s.ctx.Err() != nil }

// finishShutdown releases what the agents share once every agent has ended.
func (s *sessionRuntime) finishShutdown() {
	<-s.root.lifetime.Done()
	s.inFlightWork.Wait()
	s.shutdownErr = errors.Join(s.files.Close(), s.checkpoint.Err())
	s.trace.End()
	s.closeObservers()
	close(s.done)
	s.signalIdleChange()
}

// agentDeletion is retained only by callers and workers joining a deletion.
// The worker publishes its outcome before closing done.
type agentDeletion struct {
	done    chan struct{}
	outcome cleanupErrors
}

// endSubtreeLocked fences every affected agent before starting cleanup workers.
// The runtime lock keeps new children out and stabilizes the list of joins.
func (s *sessionRuntime) endSubtreeLocked(root *Session, remove bool) {
	children := make(map[string][]*Session)
	for _, a := range s.agents {
		children[a.parentID] = append(children[a.parentID], a)
	}
	subtree := []*Session{root}
	for i := 0; i < len(subtree); i++ {
		subtree = append(subtree, children[subtree[i].id]...)
	}
	var jobs []*Session
	var deletedIDs []string
	for _, a := range subtree {
		a.mu.Lock()
		switch {
		case remove && !a.state.Deleting():
			switch a.state {
			case lifecycle.Closing:
				a.state = lifecycle.ClosingWithDeletePending
			case lifecycle.Closed:
				a.state = lifecycle.Removing
			default:
				a.state = lifecycle.Deleting
			}
			a.cleanup.deletion = &agentDeletion{done: make(chan struct{})}
			deletedIDs = append(deletedIDs, a.id)
		case !remove && a.state.Live():
			a.state = lifecycle.Closing
		default:
			a.mu.Unlock()
			continue
		}
		a.mu.Unlock()
		jobs = append(jobs, a)
	}
	var checkpointErr error
	if len(deletedIDs) > 0 {
		checkpointErr = s.commitCheckpoint(Checkpoint{DeletedAgents: deletedIDs})
	}
	closeOutcomes := make(map[*Session]cleanupErrors)
	for _, a := range jobs {
		s.inFlightWork.Add(1)
		a.mu.Lock()
		if remove {
			a.rejectPending(ErrAgentDeleted)
		} else {
			a.rejectPending(ErrSessionClosed)
		}
		a.lifetime.Cancel()
		a.mu.Unlock()
		if !remove {
			go a.finishClose(closeOutcomes, children[a.id])
			continue
		}
		var joins []*agentDeletion
		for _, child := range children[a.id] {
			joins = append(joins, child.cleanup.deletion)
		}
		go a.finishDeletion(a.cleanup.deletion, joins, checkpointErr, a == root)
	}
}

// finishClose waits for this agent and its children to release their resources.
// closeOutcomes is scoped to workers created by this close, for span reporting.
func (a *Session) finishClose(closeOutcomes map[*Session]cleanupErrors, children []*Session) {
	s := a.runtime
	defer s.inFlightWork.Done()
	a.lifetime.InFlight.Wait()
	for _, child := range children {
		<-child.lifetime.Done()
	}
	err := a.release(true)
	s.mu.Lock()
	a.cleanup.errors.add(err)
	var spanErrors cleanupErrors
	spanErrors.add(err)
	for _, child := range children {
		spanErrors.add(closeOutcomes[child]...)
	}
	closeOutcomes[a] = spanErrors
	s.mu.Unlock()
	a.logCleanupFailure(err)
	outcome := spanErrors.join()
	a.telemetry.End(tracing.Outcome(outcome))
	a.notifySessionClosed(false, outcome)
	a.mu.Lock()
	if a.state == lifecycle.ClosingWithDeletePending {
		a.state = lifecycle.Removing
	} else {
		a.state = lifecycle.Closed
	}
	a.lifetime.Finish()
	a.mu.Unlock()
	s.signal()
}

// finishDeletion removes the agent after its own work and its descendants have
// ended. When a prior close owns release, its completion comes first.
func (a *Session) finishDeletion(deletion *agentDeletion, children []*agentDeletion, checkpointErr error, logCheckpoint bool) {
	s := a.runtime
	defer s.inFlightWork.Done()
	a.mu.Lock()
	ownsRelease := a.state == lifecycle.Deleting
	a.mu.Unlock()
	if ownsRelease {
		a.lifetime.InFlight.Wait()
	} else {
		<-a.lifetime.Done()
	}
	for _, child := range children {
		<-child.done
		deletion.outcome.add(child.outcome...)
	}
	var releaseErr error
	if ownsRelease {
		releaseErr = a.release(false)
	}
	transcriptErr := a.removeTranscript()
	s.mu.Lock()
	a.cleanup.errors.add(releaseErr, transcriptErr)
	deletion.outcome.add(a.cleanup.errors...)
	deletion.outcome.add(checkpointErr)
	s.mu.Unlock()
	a.logCleanupFailure(errors.Join(releaseErr, transcriptErr))
	if logCheckpoint {
		a.logCleanupFailure(checkpointErr)
	}
	err := deletion.outcome.join()
	if ownsRelease {
		a.telemetry.End(tracing.Outcome(err))
		a.notifySessionClosed(true, err)
	}
	s.mu.Lock()
	if parent := s.agentIndex[a.parentID]; parent != nil && err != nil {
		parent.mu.Lock()
		if parent.lifecycleErrorLocked(agentFirst) == nil && !parent.delivery.unrecordable {
			// Keep the delivered summary independent of the deleted agent's errors.
			parent.delivery.completions = append(parent.delivery.completions, background.Completion{
				ID: a.id, Kind: background.CleanupKind, Name: a.definition.baseline.name, Status: work.Failed, Err: errors.New(err.Error()),
			})
		}
		parent.mu.Unlock()
	}
	a.mu.Lock()
	a.discardStateLocked()
	a.cleanup.errors, a.cleanup.deletion = nil, nil
	delete(s.agentIndex, a.id)
	s.agents = slices.DeleteFunc(s.agents, func(other *Session) bool { return other == a })
	a.state = lifecycle.Deleted
	close(deletion.done)
	if ownsRelease {
		a.lifetime.Finish()
	}
	a.mu.Unlock()
	s.mu.Unlock()
	s.signal()
}

func (a *Session) logCleanupFailure(err error) {
	if err == nil {
		return
	}
	logger := a.runtime.logger
	if logger == nil {
		logger = slog.Default()
	}
	logger.ErrorContext(a.lifetime.Context, "agent cleanup failed", "agent_id", a.id, "error", err)
}

// discardStateLocked drops the state of a removed agent. Its identity and
// issued task handles remain inspectable. Runtime and agent locks are held.
func (a *Session) discardStateLocked() {
	emptyTools, _ := tool.NewRegistry(nil)
	a.definition.baseline = &preparedDefinition{name: a.definition.baseline.name, description: a.definition.baseline.description, tools: emptyTools}
	a.definition.turnBase, a.definition.turnPrepared = nil, nil
	a.conversation.history = messageList{}
	a.conversation.sleeping = false
	a.conversation.residencyErr = nil
	a.conversation.observation = nil
	a.runtimeContext.liveNotices = nil
	a.currentTask, a.invoked, a.delivery.completions = nil, nil, nil
	a.conversation.transcript = nil
}

// release gives up the agent's broker registration and transcript exactly once
// and returns what failed. An agent that keeps its conversation first records
// the outcomes of the work that ended with it.
func (a *Session) release(record bool) error {
	a.mu.Lock()
	inbox, valid := a.delivery.inbox, a.conversation.history.validate() == nil
	a.mu.Unlock()
	cleanupCtx := context.WithoutCancel(a.lifetime.Context)
	var err error
	if inbox != nil {
		err = a.runtime.unregisterAgent(cleanupCtx, a.id)
	}
	if record && valid {
		_, drainErr := a.drainCompletions(cleanupCtx)
		// A failed checkpoint sink is shared by the runtime. Shutdown reports it.
		if drainErr != nil && !errors.Is(drainErr, a.runtime.checkpoint.Err()) {
			err = errors.Join(err, drainErr)
		}
	}
	a.mu.Lock()
	err = errors.Join(err, a.closeTranscript())
	a.delivery.inbox = nil
	a.mu.Unlock()
	return err
}

func (a *Session) removeTranscript() error {
	a.mu.Lock()
	log := a.conversation.transcript
	a.mu.Unlock()
	if log == nil {
		return nil
	}
	if err := os.Remove(log.Path()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// discard releases an agent that was never published. Its failures are not reported.
func (a *Session) discard() {
	a.lifetime.Cancel()
	_ = a.release(false)
	_ = a.removeTranscript()
	a.telemetry.End(tracing.OutcomeError)
}

// cleanupErrors lists distinct cleanup failures. A failure is listed once even
// when several steps return it, as every commit does after the checkpoint sink
// has failed.
type cleanupErrors []error

func (e *cleanupErrors) add(errs ...error) {
	for _, err := range errs {
		if joined, ok := err.(interface{ Unwrap() []error }); ok {
			e.add(joined.Unwrap()...)
		} else if err != nil && !slices.ContainsFunc(*e, func(listed error) bool { return errors.Is(listed, err) }) {
			*e = append(*e, err)
		}
	}
}

func (e cleanupErrors) join() error { return errors.Join(e...) }

// CleanupError reports cleanup failures from this agent and its retained
// descendants. A removed agent's errors leave the tree with it.
func (a *Session) CleanupError() error {
	s := a.runtime
	s.mu.Lock()
	defer s.mu.Unlock()
	var errs cleanupErrors
	a.collectCleanupLocked(&errs)
	return errs.join()
}

func (a *Session) collectCleanupLocked(errs *cleanupErrors) {
	for _, member := range a.runtime.agents {
		if a.containsLocked(member) {
			errs.add(member.cleanup.errors...)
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
	sessionClosed := a.runtime.ctx.Err() != nil
	switch {
	case order == sessionFirst && sessionClosed:
		return ErrSessionClosed
	case a.state.Deleting():
		return ErrAgentDeleted
	case sessionClosed || !a.state.Live() || a.lifetime.Context.Err() != nil:
		return ErrSessionClosed
	}
	return nil
}

func (a *Session) lifecycleError(order fenceOrder) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.lifecycleErrorLocked(order)
}

// Closed reports whether this session has closed admission.
func (a *Session) Closed() bool { return a.lifecycleError(agentFirst) != nil }

// Cancel permanently closes admission for this subtree without waiting.
func (a *Session) Cancel() {
	s := a.runtime
	s.mu.Lock()
	a.closeLocked()
	s.mu.Unlock()
	s.signal()
}

func (a *Session) closeLocked() {
	s := a.runtime
	if a == s.root {
		s.cancelLocked()
	} else {
		s.endSubtreeLocked(a, false)
	}
}

// Done closes once subtree shutdown completes. The root also waits for shared
// runtime resources.
func (a *Session) Done() <-chan struct{} {
	if a == a.runtime.root {
		return a.runtime.done
	}
	return a.lifetime.Done()
}

// WaitClosed waits for shutdown without canceling work. The context limits
// this waiter only. It reports live subtree cleanup failures and failures from
// deletions it joined. The root also reports failures of shared resources.
func (a *Session) WaitClosed(ctx context.Context) error {
	return a.waitClosed(ctx, false)
}

// Close permanently closes admission and joins shutdown of this subtree.
// It retains conversations and task records. Closing the root also releases shared
// runtime resources; closing a child leaves its parent and siblings alive.
// The context limits waiting only; cleanup continues after a timeout.
func (a *Session) Close(ctx context.Context) error {
	return a.waitClosed(ctx, true)
}

func (a *Session) waitClosed(ctx context.Context, closeSubtree bool) error {
	if ctx == nil {
		return errNilContext
	}
	s := a.runtime
	s.mu.Lock()
	if closeSubtree {
		a.closeLocked()
	}
	var deletions []*agentDeletion
	for _, member := range s.agents {
		if member.cleanup.deletion == nil || !a.containsLocked(member) {
			continue
		}
		member.mu.Lock()
		if a == s.root || member.state == lifecycle.Deleting {
			deletions = append(deletions, member.cleanup.deletion)
		}
		member.mu.Unlock()
	}
	s.mu.Unlock()
	if closeSubtree {
		s.signal()
	}
	if err := waitCompletion(ctx, a.Done()); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var errs cleanupErrors
	a.collectCleanupLocked(&errs)
	for _, deletion := range deletions {
		errs.add(deletion.outcome...)
	}
	if a == s.root {
		errs.add(s.shutdownErr)
	}
	return errs.join()
}

// Delete permanently removes this agent and its descendants, including their
// conversations and transcript files. Workspace artifacts and issued result
// handles are preserved. Concurrent callers join the same deletion. Calls after
// removal succeed immediately. The context limits waiting only; deletion
// continues after a timeout. Do not call Delete synchronously from a callback
// or tool belonging to the deleted subtree.
func (a *Session) Delete(ctx context.Context) error {
	if ctx == nil {
		return errNilContext
	}
	s := a.runtime
	s.mu.Lock()
	if s.agentIndex[a.id] != a {
		s.mu.Unlock()
		return nil
	}
	if a.cleanup.deletion == nil {
		if s.closedLocked() {
			s.mu.Unlock()
			return ErrSessionClosed
		}
		s.deleteAgentLocked(a)
	}
	deletion := a.cleanup.deletion
	s.mu.Unlock()
	s.signal()
	if err := waitCompletion(ctx, deletion.done); err != nil {
		return err
	}
	return deletion.outcome.join()
}

// waitCompletion prefers an already published result to waiter cancellation.
func waitCompletion(ctx context.Context, done <-chan struct{}) error {
	select {
	case <-done:
		return nil
	default:
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// deleteAgentLocked fences the entire published subtree before starting cleanup.
// Deleting the root also ends the session. runtime.mu protects graph membership
// and all worker admissions.
// endAfterTaskLocked applies the configured disposition once any parent
// report has been committed.
func (s *sessionRuntime) endAfterTaskLocked(agent *Session, action agentctx.RunEndAction) {
	if action == "" {
		return
	}
	switch action {
	case agentctx.RunEndDelete:
		s.deleteAgentLocked(agent)
	case agentctx.RunEndClose:
		if agent == s.root {
			s.cancelLocked()
		} else {
			s.endSubtreeLocked(agent, false)
		}
	}
}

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
