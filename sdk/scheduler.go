package sdk

import (
	"context"

	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/work"
)

// Start admits one user message and explicitly enables this agent after cancellation.
func (a *Session) startTask(message string) (*Task, error) {
	s := a.session
	s.mu.Lock()
	defer s.mu.Unlock()
	if a.parentID != "" {
		parent := s.agentIndex[a.parentID]
		if parent == nil {
			return nil, ErrParentNotStarted
		}
		parent.mu.Lock()
		started, closed, failed := parent.started, parent.closed, parent.failed
		parent.mu.Unlock()
		if closed {
			return nil, ErrSessionClosed
		}
		if failed {
			return nil, ErrAgentFailed
		}
		if !started {
			return nil, ErrParentNotStarted
		}
	}
	var prepared []*Session
	var collect func(*Session)
	collect = func(node *Session) {
		prepared = append(prepared, node)
		for _, child := range s.agents {
			if child.parentID == node.id {
				child.mu.Lock()
				started := child.started
				child.mu.Unlock()
				if !started {
					collect(child)
				}
			}
		}
	}
	collect(a)
	messages := make(map[*Session]string, len(prepared))
	ids := make(map[*Session]string, len(prepared))
	needed := 0
	for _, node := range prepared {
		instruction := node.initialInstruction
		if node == a {
			instruction = message
		}
		messages[node] = instruction
		node.mu.Lock()
		err := node.startErrorLocked(instruction)
		node.mu.Unlock()
		if err != nil {
			return nil, err
		}
		if node.parentID != "" {
			needed++
		}

	}
	if s.runningSubagents+s.initializing+needed > s.workLimits.MaxSubagentTasks {
		return nil, ErrWorkCapacity
	}
	s.workers.Add(1)
	defer s.workers.Done()
	for _, node := range prepared {
		node.workers.Add(1)
		defer node.workers.Done()
		node.mu.Lock()
		node.scheduling = true
		node.mu.Unlock()
	}
	s.mu.Unlock()
	var allocationErr error
	for _, node := range prepared {
		id, err := s.NewID(node.ctx, "task")
		if err != nil {
			allocationErr = err
			break
		}
		ids[node] = id
	}
	s.mu.Lock()
	for _, node := range prepared {
		node.mu.Lock()
		node.scheduling = false
		node.mu.Unlock()
	}
	if allocationErr != nil {
		return nil, allocationErr
	}
	if a.parentID != "" {
		parent := s.agentIndex[a.parentID]
		if parent == nil {
			return nil, ErrParentNotStarted
		}
		parent.mu.Lock()
		closed, failed := parent.closed || parent.ctx.Err() != nil, parent.failed
		parent.mu.Unlock()
		if closed {
			return nil, ErrSessionClosed
		}
		if failed {
			return nil, ErrAgentFailed
		}
	}
	for _, node := range prepared {
		node.mu.Lock()
		err := node.startErrorLocked(messages[node])
		node.mu.Unlock()
		if err != nil {
			return nil, err
		}
	}
	if s.runningSubagents+s.initializing+needed > s.workLimits.MaxSubagentTasks {
		return nil, ErrWorkCapacity
	}
	admitted := make(map[*Session]*Task, len(prepared))
	for _, node := range prepared {
		node.mu.Lock()
		instruction := messages[node]
		node.pending = append(node.pending, pendingOperation{operation: Operation{Message: &instruction, Urgency: messaging.Urgent}, handle: &OperationHandle{done: make(chan struct{})}, bytes: len(instruction)})
		node.pendingBytes += len(instruction)
		node.started = true
		node.suppressResume = false
		var parentCtx context.Context
		if parent := s.agentIndex[node.parentID]; parent != nil {
			if task := admitted[parent]; task != nil {
				parentCtx = task.ctx
			}
		}
		task, err := s.startTaskLocked(node, parentCtx, "", ids[node])
		node.mu.Unlock()
		if err != nil {
			panic("validated recursive admission failed")
		}
		admitted[node] = task
	}
	for _, node := range prepared {
		node.mu.Lock()
		node.barrier = nil
		for _, child := range s.agents {
			if child.parentID == node.id {
				child.mu.Lock()
				task := child.active
				child.mu.Unlock()
				if task != nil {
					node.barrier = append(node.barrier, task)
				}
			}
		}
		node.mu.Unlock()
	}
	return admitted[a], nil
}

// startErrorLocked requires session.mu followed by agent.mu.
func (a *Session) startErrorLocked(message string) error {
	s := a.session
	if a.deleting {
		return ErrAgentDeleted
	}
	if s.closed || s.ctx.Err() != nil || a.closed || a.ctx.Err() != nil {
		return ErrSessionClosed
	}
	if a.active != nil || a.editing != nil || a.scheduling || len(a.pending) > 0 {
		return ErrBusy
	}
	if a.failed {
		return ErrAgentFailed
	}
	if len(message) > s.limits.MaxBytes-a.pendingBytes || len(a.pending) >= s.limits.MaxPending {
		return messaging.ErrFull
	}
	if a.parentID != "" && s.runningSubagents >= s.workLimits.MaxSubagentTasks {
		return ErrWorkCapacity
	}
	return a.history.validate()
}

func (s *sessionRuntime) signal() {
	s.notifyObservers()
	s.noticeMu.Lock()
	close(s.changed)
	s.changed = make(chan struct{})
	s.noticeMu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// startTaskLocked requires session.mu followed by the target agent.mu.
func (s *sessionRuntime) startTaskLocked(a *Session, parentCtx context.Context, origin, id string) (*Task, error) {
	if a.parentID != "" && s.runningSubagents >= s.workLimits.MaxSubagentTasks {
		return nil, ErrWorkCapacity
	}
	ctx, cancel := context.WithCancel(a.ctx)
	var stop func() bool
	if parentCtx != nil {
		stop = context.AfterFunc(parentCtx, cancel)
	}
	task := &Task{deleteOnEnd: a.parameters.DeleteOnTaskEnd, id: id, agentID: a.id, sessionID: s.id, cancel: cancel, ctx: ctx, owner: a, done: make(chan struct{}), status: TaskRunning, info: work.Info{Kind: work.AgentKind, Name: a.name, AgentID: a.id, InvokedByAgentID: a.parentID, OriginTaskID: origin, Status: work.Running}}
	for node := a; node != nil; node = s.agentIndex[node.parentID] {
		task.ancestors = append(task.ancestors, node.id)
	}
	task.info.ID = task.id
	a.active = task
	a.started = true
	a.tasks = append(a.tasks, task)
	s.tasks = append(s.tasks, task)
	s.runningTasks++
	if a.parentID != "" {
		s.runningSubagents++
		s.work = append(s.work, task)
		if parent := s.agentIndex[a.parentID]; parent != nil {
			parent.invoked = append(parent.invoked, task)
		}
	}
	s.workers.Add(1)
	a.workers.Add(1)
	definition := a.preparedDefinition
	go func() {
		defer s.workers.Done()
		defer a.workers.Done()
		s.mu.Lock()
		a.mu.Lock()
		barrier := append([]*Task(nil), a.barrier...)
		a.barrier = nil
		a.mu.Unlock()
		s.mu.Unlock()
		for _, child := range barrier {
			select {
			case <-child.Done():
			case <-ctx.Done():
			}
		}
		a.mu.Lock()
		if len(barrier) > 0 {
			ordered := make([]completion, 0, len(a.completions))
			for _, child := range barrier {
				for _, c := range a.completions {
					if c.id == child.id {
						ordered = append(ordered, c)
					}
				}
			}
			for _, c := range a.completions {
				found := false
				for _, child := range barrier {
					if c.id == child.id {
						found = true
						break
					}
				}
				if !found {
					ordered = append(ordered, c)
				}
			}
			a.completions = ordered
		}
		a.mu.Unlock()
		result, err, canceled := a.executeTask(ctx, task, definition)
		cancel()
		if stop != nil {
			stop()
		}
		s.mu.Lock()
		a.mu.Lock()
		a.failed = a.failed || (err != nil && !canceled)
		a.active = nil
		if canceled {
			a.suppressResume = true
		}
		if err != nil {
			a.rejectPending(ErrAgentFailed)
		}
		a.mu.Unlock()
		if a.parentID != "" {
			s.runningSubagents--
			parent := s.agentIndex[a.parentID]
			if parent != nil {
				parent.mu.Lock()
				if !parent.deleting {
					parent.completions = append(parent.completions, completion{id: task.id, kind: work.AgentKind, name: task.info.Name, status: terminalStatus(err, canceled), text: result.Text, err: err})
				}
				parent.mu.Unlock()
			}
		}
		if task.deleteOnEnd {
			s.deleteAgentLocked(a)
		}
		task.finish(result, err, canceled)
		s.runningTasks--
		s.mu.Unlock()
		s.signal()
	}()
	s.notifyObservers()
	return task, nil
}

func (s *sessionRuntime) schedule() {
	defer s.workers.Done()
	for {
		select {
		case <-s.ctx.Done():
			s.mu.Lock()
			for _, a := range s.agents {
				a.mu.Lock()
				a.rejectPending(ErrSessionClosed)
				a.mu.Unlock()
			}
			s.mu.Unlock()
			s.signalIdleChange()
			return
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
	inboxPending := !s.delivery.DisableIdleWakeup && a.inbox != nil && a.inboxVersion != a.inboxChecked
	runnable := !a.failed && !a.suppressResume
	capacity := a.parentID == "" || s.runningSubagents < s.workLimits.MaxSubagentTasks
	configurationOnly := a.configurationFirstLocked()
	workPending := (!a.failed && configurationOnly) || len(a.completions) > 0 || (runnable && capacity && (len(a.pending) > 0 || inboxPending || a.continuation))
	eligible := (a.started || a.parentID == "" || configurationOnly) && !a.deleting && !a.closed && a.ctx.Err() == nil && !s.closed && s.ctx.Err() == nil && a.active == nil && a.editing == nil && !a.scheduling && workPending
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

// deliverScheduled owns the agent reservation and joins both owner lifetimes.
func (s *sessionRuntime) deliverScheduled(a *Session, inboxPending bool) {
	defer s.workers.Done()
	defer a.workers.Done()
	idleUpdates, idleErr := a.applyIdleUpdates(a.ctx)
	if err := idleErr; err != nil {
		a.mu.Lock()
		a.failed = true
		a.rejectPending(err)
		a.mu.Unlock()
	}
	// The scheduling reservation excludes tasks and context editors during delivery.
	a.mu.Lock()
	hasCompletion := len(a.completions) > 0
	historyErr := a.history.validate()
	valid := historyErr == nil
	runnable := !a.closed && a.ctx.Err() == nil && (a.started || a.parentID == "") && !a.failed && !a.suppressResume && valid
	localWork := len(a.pending) > 0 || a.continuation || hasCompletion
	checkInbox := inboxPending && runnable && !localWork
	a.mu.Unlock()
	completed := false
	if hasCompletion && valid {
		var err error
		completed, err = a.drainCompletions(a.ctx)
		if err != nil {
			a.mu.Lock()
			a.failed = true
			a.mu.Unlock()
		}
	}
	delivered := 0
	if checkInbox {
		var err error
		delivered, err = a.deliverBatch(a.ctx, "", IdleWakeupDelivery, false)
		if err != nil && a.ctx.Err() == nil {
			d := a.configuration()
			if len(d.callbacks.OnEvent) > 0 {
				a.emitWorkEvent(a.ctx, d, "", Event{Kind: SchedulingFailed, Err: err})
			}
		}
	}
	s.mu.Lock()
	capacity := a.parentID == "" || s.runningSubagents < s.workLimits.MaxSubagentTasks
	s.mu.Unlock()
	a.mu.Lock()
	if completed || delivered > 0 {
		historyErr = a.history.validate()
		valid = historyErr == nil
	}
	hasInput := false
	for _, p := range a.pending {
		if p.operation.Update == nil {
			hasInput = true
			break
		}
	}
	needTask := (a.started || a.parentID == "") && !a.closed && a.ctx.Err() == nil && !a.failed && !a.suppressResume && !a.configurationFirstLocked() && (completed || delivered > 0 || hasInput || a.continuation)
	a.mu.Unlock()
	var taskID string
	var allocationErr error
	if needTask && capacity && valid {
		taskID, allocationErr = s.NewID(a.ctx, "task")
	}
	s.mu.Lock()
	a.mu.Lock()
	a.scheduling = false
	if allocationErr != nil && !a.deleting && !s.closed && a.ctx.Err() == nil {
		a.failed = true
		a.rejectPending(allocationErr)
	}
	if completed || delivered > 0 {
		a.continuation = true
	}
	if taskID != "" && !a.deleting && !s.closed && s.ctx.Err() == nil && !a.failed && !a.suppressResume && (len(a.pending) > 0 || a.continuation) {
		_, _ = s.startTaskLocked(a, nil, "", taskID)
	}
	if needTask && historyErr != nil {
		a.rejectPending(historyErr)
	}
	capacity = a.parentID == "" || s.runningSubagents < s.workLimits.MaxSubagentTasks
	unchecked := !s.delivery.DisableIdleWakeup && a.inbox != nil && a.inboxVersion != a.inboxChecked
	retry := !a.deleting && !a.closed && a.ctx.Err() == nil && !s.closed && a.ctx.Err() == nil && a.active == nil && valid &&
		(len(a.completions) > 0 || (!a.failed && (a.configurationFirstLocked() || (!a.suppressResume && capacity && (unchecked || len(a.pending) > 0 || a.continuation)))))
	a.mu.Unlock()
	s.mu.Unlock()
	for _, p := range idleUpdates {
		close(p.handle.done)
	}
	if allocationErr != nil && a.ctx.Err() == nil {
		d := a.configuration()
		if len(d.callbacks.OnEvent) > 0 {
			a.emitWorkEvent(a.ctx, d, "", Event{Kind: SchedulingFailed, Err: allocationErr})
		}
	}
	if retry {
		s.signal()
	} else {
		s.signalIdleChange()
	}
}

func (s *sessionRuntime) signalIdleChange() {
	s.notifyObservers()
	s.noticeMu.Lock()
	close(s.changed)
	s.changed = make(chan struct{})
	s.noticeMu.Unlock()
}

// WaitIdle waits for tasks, background work, and deliverable completions. It does
// not cancel them. Suppressed/failed agents retain blocked work without running.
func (s *sessionRuntime) WaitIdle(ctx context.Context) error {
	if ctx == nil {
		return errNilContext
	}
	for {
		s.noticeMu.Lock()
		changed := s.changed
		s.noticeMu.Unlock()
		s.mu.Lock()
		idle := s.runningTasks == 0 && s.runningTools == 0 && s.initializing == 0 && s.deletions == 0
		if idle {
			for _, a := range s.agents {
				a.mu.Lock()
				inboxPending := !s.delivery.DisableIdleWakeup && a.inbox != nil && a.inboxVersion != a.inboxChecked
				busy := a.scheduling || a.editing != nil || len(a.pending) > 0
				if !busy && !a.failed && (len(a.completions) > 0 || (!a.suppressResume && (a.continuation || inboxPending))) {
					busy = a.history.validate() == nil
				}
				a.mu.Unlock()
				if busy {
					idle = false
					break
				}
			}
		}
		deletionErr := s.deletionErr
		s.mu.Unlock()
		if idle {
			return deletionErr
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}
