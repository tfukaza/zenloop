package sdk

import (
	"context"
	"errors"
	"github.com/tfukaza/zenloop/sdk/tracing"
	"os"
	"slices"

	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/tool"
)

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
		if s.closed || s.ctx.Err() != nil {
			s.mu.Unlock()
			return ErrSessionClosed
		}
		s.deleteAgentLocked(a)
	}
	a.mu.Lock()
	done := a.deleted
	a.mu.Unlock()
	s.mu.Unlock()
	s.signal()
	select {
	case <-done:
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.deleteErr
	default:
	}
	select {
	case <-done:
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.deleteErr
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (a *Session) checkDeleted() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.deleting {
		return ErrAgentDeleted
	}
	return nil
}

// deleteAgentLocked fences the entire published subtree before starting cleanup.
// runtime.mu protects graph membership and all worker admissions.
func (s *sessionRuntime) deleteAgentLocked(root *Session) {
	children := make(map[string][]*Session)
	for _, a := range s.agents {
		children[a.parentID] = append(children[a.parentID], a)
	}
	agents := []*Session{root}
	for i := 0; i < len(agents); i++ {
		agents = append(agents, children[agents[i].id]...)
	}
	var admitted []*Session
	for _, a := range agents {
		a.mu.Lock()
		if a.deleting {
			a.mu.Unlock()
			continue
		}
		a.deleting = true
		a.deleted = make(chan struct{})
		if err := a.commitAgentLocked(); err != nil {
			s.deletionErr = errors.Join(s.deletionErr, err)
		}
		a.rejectPending(ErrAgentDeleted)
		a.deleteChildren = children[a.id]
		a.cancel()
		s.deletions++
		s.workers.Add(1)
		a.mu.Unlock()
		admitted = append(admitted, a)
	}
	for _, a := range admitted {
		go a.finishDeletion()
	}
	if root == s.root {
		s.cancelLocked()
	}
}

func (a *Session) finishDeletion() {
	s := a.session
	defer s.workers.Done()
	a.workers.Wait()
	var childErrors error
	for _, child := range a.deleteChildren {
		child.mu.Lock()
		done := child.deleted
		child.mu.Unlock()
		<-done
		child.mu.Lock()
		childErrors = errors.Join(childErrors, child.deleteErr)
		child.mu.Unlock()
	}
	cleanupCtx := context.WithoutCancel(a.ctx)
	var cleanupErr error
	if a.inbox != nil {
		err := s.broker.Unregister(cleanupCtx, a.id)
		if !errors.Is(err, messaging.ErrUnregistered) && !errors.Is(err, messaging.ErrClosed) {
			cleanupErr = errors.Join(cleanupErr, err)
		}
	}
	a.mu.Lock()
	if a.transcript != nil {
		path := a.transcript.path
		cleanupErr = errors.Join(cleanupErr, a.closeTranscript())
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			cleanupErr = errors.Join(cleanupErr, err)
		}
	}
	a.mu.Unlock()
	a.span.End(tracing.Result{Outcome: traceOutcome(errors.Join(cleanupErr, childErrors))})
	registry, _ := tool.NewRegistry(nil)
	s.mu.Lock()
	a.mu.Lock()
	if s.checkpoint != nil {
		agent := a.agentCheckpointLocked()
		agent.Status = AgentDeleted
		cleanupErr = errors.Join(cleanupErr, s.commitCheckpoint(Checkpoint{Agent: &agent}))
	}
	a.preparedDefinition = &preparedDefinition{name: a.name, description: a.description, tools: registry}
	a.turnBase, a.turnPrepared = nil, nil
	a.history = messageList{}
	a.sleeping = false
	a.residencyErr = nil
	a.observation = nil
	a.updateNotices = nil
	a.tasks, a.invoked, a.completions = nil, nil, nil
	a.transcript, a.inbox, a.deleteChildren = nil, nil, nil
	a.continuation = false
	a.deleteErr = errors.Join(cleanupErr, childErrors)
	s.deletionErr = errors.Join(s.deletionErr, cleanupErr)
	a.recordCleanupLocked(cleanupErr)
	if s.root == a {
		s.inbox = nil
	}
	delete(s.agentIndex, a.id)
	s.agents = slices.DeleteFunc(s.agents, func(other *Session) bool { return other == a })
	s.deletions--
	close(a.deleted)
	if a.closeDone == nil {
		a.closeDone = make(chan struct{})
	}
	a.closeErr = errors.Join(a.closeErr, a.deleteErr)
	a.doneOnce.Do(func() { close(a.closeDone) })
	a.mu.Unlock()
	s.mu.Unlock()
	s.signal()
}

// Tasks returns all admitted task handles, independently of agent deletion.
func (s *sessionRuntime) Tasks() []*Task {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.tasks)
}
