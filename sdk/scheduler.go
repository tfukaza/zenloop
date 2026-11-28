package sdk

import (
	"context"
	"errors"
	"github.com/tfukaza/zenloop/sdk/tracing"
	"time"

	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/work"
)

// Start admits one user message and explicitly enables this agent after cancellation.
func (a *Session) startTask(message string) (*Task, error) {
	return a.startInput(UserMessage{Text: message})
}
func (a *Session) startInput(input UserMessage) (*Task, error) {
	return a.admitInput(input, false)
}

func (a *Session) admitInput(input UserMessage, supervised bool) (*Task, error) {
	message := input.Text
	if input.Content != nil {
		message = model.ContentText(input.Content)
	}
	_, inputBytes, inputErr := input.freeze()
	if inputErr != nil {
		return nil, inputErr
	}
	if err := a.wake(a.ctx); err != nil {
		return nil, err
	}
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
		a.mu.Lock()
		childStarted := a.started
		a.mu.Unlock()
		if !started && !a.forked && !childStarted && !supervised {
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
				if !started && !child.forked {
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
		if err == nil && node == a && inputBytes > s.limits.MaxBytes-node.pendingBytes {
			err = messaging.ErrFull
		}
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
		if err == nil && node == a && inputBytes > s.limits.MaxBytes-node.pendingBytes {
			err = messaging.ErrFull
		}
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
		inputBytes := len(instruction)
		op := Operation{Message: &instruction, Urgency: messaging.Urgent}
		if node == a {
			v, n, e := input.freeze()
			if e != nil {
				panic("validated input became invalid")
			}
			inputBytes = n
			op = Operation{Input: &v, Urgency: messaging.Urgent}
		}
		handle := &OperationHandle{done: make(chan struct{})}
		if s.checkpoint != nil {
			op.Checkpoint = true
			handle.id = OperationID(newInternalID())
		}
		pending := pendingOperation{operation: op, handle: handle, bytes: inputBytes}
		node.pending = append(node.pending, pending)
		node.pendingBytes += inputBytes
		var parentCtx context.Context
		if parent := s.agentIndex[node.parentID]; parent != nil {
			if task := admitted[parent]; task != nil {
				parentCtx = task.ctx
			}
		}
		receipt := operationCheckpoint(node.id, pending, ids[node], "pending", nil)
		task, err := s.startTaskLocked(node, parentCtx, "", ids[node], receipt)
		if err != nil {
			node.pending = node.pending[:len(node.pending)-1]
			node.pendingBytes -= inputBytes
			node.mu.Unlock()
			for _, started := range admitted {
				started.Cancel()
			}
			return nil, err
		}
		node.suppressResume = false
		node.mu.Unlock()
		task.supervised = supervised && node == a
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
	if a.sleeping {
		return ErrBusy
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
func (s *sessionRuntime) startTaskLocked(a *Session, parentCtx context.Context, origin, id string, operation *OperationCheckpoint) (*Task, error) {
	if a.parentID != "" && s.runningSubagents >= s.workLimits.MaxSubagentTasks {
		return nil, ErrWorkCapacity
	}
	info := work.Info{ID: id, Kind: work.AgentKind, Name: a.name, AgentID: a.id, InvokedByAgentID: a.parentID, OriginTaskID: origin, Status: work.Running}
	if s.checkpoint != nil {
		agent := a.agentCheckpointLocked()
		if s.agentIndex[a.id] == nil {
			agent = a.creationCheckpointLocked()
		}
		agent.Status, agent.ActiveTaskID, agent.Started = AgentRunning, id, true
		started := &TaskCheckpoint{Info: info, Status: TaskRunning}
		if err := s.commitCheckpoint(Checkpoint{Agent: &agent, Task: started, Operation: operation}); err != nil {
			return nil, err
		}
	}
	ctx, cancel := context.WithCancel(a.ctx)
	var stop func() bool
	if parentCtx != nil {
		stop = context.AfterFunc(parentCtx, cancel)
	}
	task := &Task{traceReady: make(chan struct{}), deleteOnEnd: a.parameters.DeleteOnTaskEnd, id: id, agentID: a.id, sessionID: s.id, cancel: cancel, ctx: ctx, owner: a, done: make(chan struct{}), status: TaskRunning, info: info}
	for node := a; node != nil; node = s.agentIndex[node.parentID] {
		task.ancestors = append(task.ancestors, node.id)
	}
	a.active = task
	a.awaitAssignment = false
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
	var queuedAt time.Time
	if s.tracing != nil {
		queuedAt = time.Now()
	}
	go func() {
		defer s.workers.Done()
		defer a.workers.Done()
		var measurements map[string]float64
		if !queuedAt.IsZero() {
			measurements = map[string]float64{"task.queue.duration": time.Since(queuedAt).Seconds()}
		}
		ctx, taskSpan := s.tracing.StartSpan(ctx, tracing.Operation{Name: task.id, Kind: tracing.KindTask, Attributes: map[string]string{"agent_id": a.id, "task_id": task.id}})
		task.mu.Lock()
		task.traceIdentity = tracing.Context(ctx)
		task.mu.Unlock()
		close(task.traceReady)
		var traceErr error
		defer func() { taskSpan.End(tracing.Result{Outcome: traceOutcome(traceErr), Measurements: measurements}) }()
		s.mu.Lock()
		a.mu.Lock()
		barrier := append([]*Task(nil), a.barrier...)
		a.barrier = nil
		a.mu.Unlock()
		s.mu.Unlock()
		var childWaitStarted time.Time
		if len(barrier) > 0 && s.tracing != nil {
			childWaitStarted = time.Now()
		}
		for _, child := range barrier {
			select {
			case <-child.Done():
			case <-ctx.Done():
			}
		}
		if !childWaitStarted.IsZero() {
			s.tracing.Emit(ctx, tracing.Event{Kind: tracing.EventTaskChildWait, Attributes: map[string]string{"agent_id": a.id, "task_id": task.id, "outcome": traceOutcome(ctx.Err())}, Measurements: map[string]float64{"task.child_wait.duration": time.Since(childWaitStarted).Seconds()}})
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
		traceErr = err
		taskSpan.End(tracing.Result{Outcome: traceOutcome(err), Measurements: measurements})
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
		if s.checkpoint != nil {
			agent := a.agentCheckpointLocked()
			finalInfo := info
			finalInfo.Status = terminalStatus(err, canceled)
			outcome := &TaskCheckpoint{Info: finalInfo, Status: taskStatus(err, canceled), Result: result.clone()}
			if err != nil {
				outcome.Error = err.Error()
			}
			if checkpointErr := s.commitCheckpoint(Checkpoint{Agent: &agent, Task: outcome}); checkpointErr != nil {
				err = errors.Join(err, checkpointErr)
				a.failed = true
			}
		}
		a.mu.Unlock()
		if a.parentID != "" {
			s.runningSubagents--
			parent := s.agentIndex[a.parentID]
			if parent != nil {
				parent.mu.Lock()
				if !parent.deleting && (parent.started || !task.supervised) {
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
	var tick <-chan time.Time
	if after := s.hibernation.IdleTimeout; after > 0 {
		ticker := time.NewTicker(max(time.Millisecond, min(after/2, time.Second)))
		defer ticker.Stop()
		tick = ticker.C
	}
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
			if a.session.tracing != nil {
				a.emitWorkEvent(a.ctx, "", diagnosticEvent{Kind: tracing.EventSchedulingFailed, Err: err})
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
		if p.operation.Update == nil && p.operation.reload == nil {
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
		if _, err := s.startTaskLocked(a, nil, "", taskID, nil); err != nil {
			a.failed = true
			a.rejectPending(err)
		}
	}
	if needTask && historyErr != nil {
		a.rejectPending(historyErr)
	}
	capacity = a.parentID == "" || s.runningSubagents < s.workLimits.MaxSubagentTasks
	unchecked := a.inboxCanWakeLocked()
	retry := !a.deleting && !a.closed && a.ctx.Err() == nil && !s.closed && a.ctx.Err() == nil && a.active == nil && valid &&
		(len(a.completions) > 0 || (!a.failed && (a.configurationFirstLocked() || (!a.suppressResume && capacity && (unchecked || len(a.pending) > 0 || a.continuation)))))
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
				inboxPending := a.inboxCanWakeLocked()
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
