package sdk

import (
	"context"
	"errors"
	"github.com/tfukaza/zenloop/sdk/tracing"

	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/work"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

// Root returns the root of the host-owned agent tree.
func (a *Session) Root() *Session { return a.session.root }

// WorkingDir returns the shared runtime working directory.
func (a *Session) WorkingDir() string { return a.session.WorkingDir() }

// Files borrows the shared runtime filesystem. Do not close it.
func (a *Session) Files() *workspace.FS { return a.session.Files() }

// SetWorkLimits changes the shared runtime work limits.
func (a *Session) SetWorkLimits(l WorkLimits) error { return a.session.SetWorkLimits(l) }

// NewID allocates an identity within the shared runtime.
func (a *Session) NewID(ctx context.Context, prefix string) (string, error) {
	return a.session.NewID(ctx, prefix)
}

// Observe registers coalesced state invalidations until the caller or this session closes.
// Shared runtime changes may cause extra notifications; read this session's scoped snapshots.
func (a *Session) Observe(ctx context.Context) (*Subscription, error) {
	return a.session.subscribe(ctx, a)
}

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
func (a *Session) containsLocked(child *Session) bool {
	for child != nil {
		if child == a {
			return true
		}
		child = a.session.agentIndex[child.parentID]
	}
	return false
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

// Start admits an assignment and recursively starts never-started, prepared children.
// Children run concurrently; this session waits for every participating child before
// its first model call. Completed children are not restarted. A direct child start
// requires its parent to have started; otherwise it returns ErrParentNotStarted.
// Busy, failed, or closed sessions reject admission without starting work.
func (a *Session) Start(message string) error { _, err := a.startTask(message); return err }

// StartAssignment admits a host-supervised assignment and returns its exact
// task handle. It can start a prepared child of an idle host coordinator.
func (a *Session) StartAssignment(message string) (*Task, error) {
	return a.admitInput(UserMessage{Text: message}, true)
}

// Wait waits for current subtree work, completion delivery, and summaries to settle.
// It returns this session's latest retained assignment result, or ErrNotStarted if
// no assignment has started. Canceling ctx stops only this waiter and returns no
// partial result. Repeated waits retain the outcome until new work completes.
func (a *Session) Wait(ctx context.Context) (TaskResult, error) {
	if ctx == nil {
		return TaskResult{}, errNilContext
	}
	a.mu.Lock()
	started := a.started || len(a.tasks) > 0
	a.mu.Unlock()
	if !started {
		return TaskResult{}, ErrNotStarted
	}
	if err := a.WaitIdle(ctx); err != nil {
		return TaskResult{}, err
	}
	var task *Task
	for _, candidate := range a.Tasks() {
		if candidate.agentID == a.id {
			task = candidate
		}
	}
	if task == nil {
		return TaskResult{}, ErrNotStarted
	}
	return task.Wait(ctx)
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
			inboxPending := child.inboxCanWakeLocked()
			active := child.active != nil || child.scheduling || child.editing != nil || child.deleting
			if !child.closed && child.ctx.Err() == nil {
				active = active || len(child.pending) > 0
			}
			if !child.closed && child.ctx.Err() == nil && !child.failed {
				active = active || len(child.completions) > 0
				if !child.suppressResume {
					active = active || child.continuation || inboxPending
				}
			}
			if child.closed && child.closeDone != nil {
				select {
				case <-child.closeDone:
				default:
					active = true
				}
			}
			if active && child.sleeping && child.waking == nil && !child.scheduling && child.residencyErr != nil {
				wakeErr = errors.Join(wakeErr, child.residencyErr)
			}
			busy = busy || active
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
		if a == s.root {
			busy = busy || s.initializing > 0 || s.deletions > 0
		}
		deletionErr := a.deletionErrorLocked()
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

// Closed reports whether this session has closed admission.
func (a *Session) Closed() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.closed || a.ctx.Err() != nil
}

// Cancel permanently closes admission for this subtree without waiting.
func (a *Session) Cancel() {
	s := a.session
	if a == s.root {
		s.Cancel()
		return
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	var nodes []*Session
	for _, node := range s.agents {
		if a.containsLocked(node) {
			nodes = append(nodes, node)
		}
	}
	for _, node := range nodes {
		node.closeOnce.Do(func() {
			s.workers.Add(1)
			node.mu.Lock()
			node.closed = true
			if node.closeDone == nil {
				node.closeDone = make(chan struct{})
			}
			node.rejectPending(ErrSessionClosed)
			node.cancel()
			node.mu.Unlock()
			var children []*Session
			for _, child := range nodes {
				if child.parentID == node.id {
					children = append(children, child)
				}
			}
			go func() {
				defer s.workers.Done()
				node.workers.Wait()
				var cleanupErr error
				for _, child := range children {
					<-child.Done()
					child.mu.Lock()
					cleanupErr = errors.Join(cleanupErr, child.closeErr)
					child.mu.Unlock()
				}
				if node.inbox != nil && s.broker != nil {
					err := s.broker.Unregister(context.Background(), node.id)
					if !errors.Is(err, messaging.ErrUnregistered) && !errors.Is(err, messaging.ErrClosed) {
						cleanupErr = errors.Join(cleanupErr, err)
					}
				}
				node.mu.Lock()
				cleanupErr = errors.Join(cleanupErr, node.closeTranscript())
				node.inbox = nil
				node.closeErr = cleanupErr
				node.mu.Unlock()
				s.mu.Lock()
				node.recordCleanupLocked(cleanupErr)
				s.mu.Unlock()
				node.span.End(tracing.Result{Outcome: traceOutcome(cleanupErr)})
				node.mu.Lock()
				node.doneOnce.Do(func() { close(node.closeDone) })
				node.mu.Unlock()
				s.signal()
			}()
		})
	}
	s.mu.Unlock()
	s.signal()
}

// Done closes once subtree shutdown completes.
func (a *Session) Done() <-chan struct{} {
	if a == a.session.root {
		return a.session.Done()
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closeDone == nil {
		a.closeDone = make(chan struct{})
	}
	return a.closeDone
}

// WaitClosed waits for shutdown and retained cleanup errors without canceling work.
// Its context limits this waiter only. Done closes at the same shutdown boundary.
func (a *Session) WaitClosed(ctx context.Context) error {
	if a == a.session.root {
		return a.session.Wait(ctx)
	}
	if ctx == nil {
		return errNilContext
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-a.Done():
		a.session.mu.Lock()
		err := errors.Join(a.closeErr, a.subtreeCleanupErr)
		a.session.mu.Unlock()
		return err
	}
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

func (a *Session) deletionErrorLocked() error {
	if a == a.session.root {
		return a.session.deletionErr
	}
	return errors.Join(a.deleteErr, a.subtreeCleanupErr)
}

func (a *Session) recordCleanupLocked(err error) {
	if err == nil {
		return
	}
	for node := a; node != nil; node = a.session.agentIndex[node.parentID] {
		node.subtreeCleanupErr = errors.Join(node.subtreeCleanupErr, err)
	}
}
