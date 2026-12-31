package sdk

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/internal/background"
	"github.com/tfukaza/zenloop/sdk/internal/execution"
	"github.com/tfukaza/zenloop/sdk/internal/identity"

	"github.com/tfukaza/zenloop/sdk/internal/scheduler"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tracing"
	"github.com/tfukaza/zenloop/sdk/work"
)

// Start admits one run on this session and resumes it after Stop.
// An empty initial input uses the instruction supplied when preparing the child.
func (a *Session) Start(message string) error { return a.StartInput(UserMessage{Text: message}) }

// StartInput starts a run with independently owned multipart input.
func (a *Session) StartInput(v UserMessage) error {
	_, err := a.admitInput(v)
	return err
}

// UserMessage supplies either text or ordered multipart input.
type UserMessage struct {
	Text    string              `json:"text,omitempty"`
	Content []model.ContentPart `json:"content,omitempty"`
}

func (a *Session) admitInput(input UserMessage) (_ *sessionTask, err error) {
	s := a.runtime
	s.mu.Lock()
	a.mu.Lock()
	if !a.hasAssignmentLocked() && input.Text == "" && input.Content == nil {
		input.Text = a.instruction
	}
	parts, size, err := execution.FreezeInput(input.Text, input.Content)
	input.Content = parts
	if err == nil {
		err = a.startErrorLocked(size)
	}
	if err != nil {
		a.mu.Unlock()
		s.mu.Unlock()
		return nil, err
	}
	a.beginExclusiveLocked(AgentPreparingTask)
	a.startActivityLocked(AgentActivityPreparingTask)
	a.lifecycle.InFlight.Add(1)
	s.inFlightWork.Add(1)
	a.mu.Unlock()
	s.mu.Unlock()
	defer a.lifecycle.InFlight.Done()
	defer s.inFlightWork.Done()

	wakeErr := a.wake(a.lifecycle.Context)
	var id string
	if wakeErr == nil {
		id, wakeErr = s.NewID(a.lifecycle.Context, "task")
	}

	s.mu.Lock()
	a.mu.Lock()
	defer func() {
		a.finishExclusiveLocked(AgentPreparingTask)
		a.finishActivityLocked(AgentActivityPreparingTask)
		a.mu.Unlock()
		s.mu.Unlock()
		if err != nil {
			s.signal()
		}
	}()
	if wakeErr != nil {
		if ended := a.lifecycleErrorLocked(agentFirst); ended != nil {
			return nil, ended
		}
		return nil, wakeErr
	}
	a.finishExclusiveLocked(AgentPreparingTask)
	if err := a.startErrorLocked(size); err != nil {
		return nil, err
	}
	if parent := s.agentIndex[a.parentID]; parent != nil {
		parent.mu.Lock()
		failed := parent.baseStateLocked() == AgentFailed
		parent.mu.Unlock()
		if failed {
			return nil, ErrAgentFailed
		}
	}
	op := Operation{Input: &input, Urgency: messaging.Urgent, Checkpoint: s.checkpoint != nil}
	handle := &OperationHandle{done: make(chan struct{})}
	if op.Checkpoint {
		handle.id = OperationID(identity.Opaque())
	}
	pending := pendingOperation{operation: op, handle: handle, bytes: size}
	a.workQueue.pending = append(a.workQueue.pending, pending)
	a.workQueue.pendingBytes += size
	task, err := s.startTaskLocked(a, nil, id, operationCheckpoint(a.id, pending, OperationPending, nil), false)
	if err != nil {
		a.workQueue.pending = a.workQueue.pending[:len(a.workQueue.pending)-1]
		a.workQueue.pendingBytes -= size
	}
	return task, err
}

// admissionError preserves the lifecycle reason when shutdown interrupts a wake or ID allocation.
func (a *Session) admissionError(err error, order fenceOrder) error {
	if ended := a.lifecycleError(order); ended != nil {
		return ended
	}
	return err
}

// interruptionLocked is the reason work queued behind interrupted work is
// rejected: the agent's ending when it has ended, otherwise its failure. A task
// that the backend context canceled can end before the close has rejected the
// queue, and must give the same answer. agent.mu is held.
func (a *Session) interruptionLocked() error {
	if ended := a.lifecycleErrorLocked(agentFirst); ended != nil {
		return ended
	}
	if a.state == AgentStopping || a.state == AgentStopped {
		return ErrAgentStopped
	}
	return ErrAgentFailed
}

// idleAdmission states what one host operation needs beyond an open, unreserved,
// healthy agent.
type idleAdmission struct {
	order  fenceOrder
	action sessionAction
	// conversation is set by operations that read or write history, which a
	// hibernated agent cannot serve until it is awake.
	conversation bool
	// emptyQueue is set by Start, whose instruction must not overtake queued work.
	emptyQueue bool
}

// idleAdmissionErrorLocked is the one rule for operations that need an idle
// agent: ended, then busy, then failed, then stopped. agent.mu is held.
func (a *Session) idleAdmissionErrorLocked(need idleAdmission) error {
	if err := a.lifecycleErrorLocked(need.order); err != nil {
		return err
	}
	err := a.state.admit(need.action)
	if errors.Is(err, ErrBusy) || need.conversation && a.conversation.sleeping || need.emptyQueue && len(a.workQueue.pending) > 0 {
		return ErrBusy
	}
	return err
}

// startErrorLocked requires session.mu followed by agent.mu.
func (a *Session) startErrorLocked(size int) error {
	if err := a.idleAdmissionErrorLocked(idleAdmission{order: agentFirst, action: actionStart, emptyQueue: true}); err != nil {
		return err
	}
	if size > a.runtime.limits.MaxBytes-a.workQueue.pendingBytes || len(a.workQueue.pending) >= a.runtime.limits.MaxPending {
		return messaging.ErrFull
	}
	return a.conversation.history.validate()
}

// startTaskLocked requires runtime.mu followed by the target agent.mu.
func (s *sessionRuntime) startTaskLocked(a *Session, parentCtx context.Context, id string, operation *OperationCheckpoint, delivered bool) (*sessionTask, error) {
	info := work.Info{ID: a.id, Kind: work.AgentKind, Name: a.configuration.baseline.name, AgentID: a.id, InvokedByAgentID: a.parentID}
	if s.checkpoint != nil {
		agent := a.agentCheckpointLocked()
		if s.agentIndex[a.id] == nil {
			agent = a.creationCheckpointLocked()
		}
		agent.State, agent.Task = AgentRunning, &TaskCheckpoint{ID: id}
		if err := s.commitCheckpoint(Checkpoint{Agent: &agent, Operation: operation}); err != nil {
			return nil, err
		}
	}
	ctx, cancel := context.WithCancel(a.lifecycle.Context)
	task := &sessionTask{traceReady: make(chan struct{}), runEnd: a.configuration.baseline.parameters.RunEnd, id: id, cancel: cancel, ctx: ctx, done: make(chan struct{}), info: info}
	task.owner.Store(a)
	a.activeTask = task
	a.workQueue.awaitAssignment = false
	a.setStateLocked(AgentRunning)
	var stop func() bool
	if parentCtx != nil {
		stop = context.AfterFunc(parentCtx, task.Cancel)
	}
	s.inFlightWork.Add(1)
	a.lifecycle.InFlight.Add(1)
	definition := a.configuration.baseline
	before := slices.Clip(definition.callbacks.BeforeTask)
	for _, callbacks := range a.taskCallbackSetsLocked() {
		before = append(before, callbacks.BeforeTask...)
	}
	var queuedAt time.Time
	if s.tracing != nil {
		queuedAt = time.Now()
	}
	go func() {
		defer s.inFlightWork.Done()
		defer a.lifecycle.InFlight.Done()
		defer cancel()
		if stop != nil {
			defer stop()
		}
		var measurements map[string]float64
		if !queuedAt.IsZero() {
			measurements = map[string]float64{"task.queue.duration": time.Since(queuedAt).Seconds()}
		}
		ctx, taskSpan := s.tracing.StartSpan(ctx, tracing.Operation{Name: task.id, Kind: tracing.KindTask, Attributes: map[string]string{"agent_id": a.id, "task_id": task.id}})
		task.traceIdentity = tracing.Context(ctx)
		close(task.traceReady)
		started := time.Now()
		result, err := a.executeTask(ctx, task, definition, before, delivered)
		s.mu.Lock()
		a.mu.Lock()
		if err == nil && task.ctx.Err() != nil {
			err = task.ctx.Err()
			result.Text, result.Output = "", nil
		}
		exitState := taskExitState(a.state, err)
		if a.state == AgentRunning {
			a.setStateLocked(AgentFinishingTask)
		}
		a.startActivityLocked(AgentActivityFinishingTask)
		a.agentContext.liveNotices = slices.DeleteFunc(a.agentContext.liveNotices, func(n *SystemNotice) bool { return n.spec.CurrentRun })
		if exitState == AgentFailed || exitState == AgentStopped {
			a.rejectPending(a.interruptionLocked())
		}
		receipt := TaskReceipt{TaskID: task.id, Result: result, Err: err}
		if s.checkpoint != nil && !a.state.Deleting() {
			agent := a.agentCheckpointLocked()
			agent.State, agent.Task = exitState, checkpointTask(receipt)
			if checkpointErr := s.commitCheckpoint(Checkpoint{Agent: &agent}); checkpointErr != nil {
				receipt.Err = errors.Join(err, checkpointErr)
				receipt.Result.Text, receipt.Result.Output = "", nil
				exitState = AgentFailed
				a.failLocked()
				a.rejectPending(a.interruptionLocked())
			}
		}
		after := slices.Clip(definition.callbacks.AfterTask)
		for _, callbacks := range a.taskCallbackSetsLocked() {
			after = append(after, callbacks.AfterTask...)
		}
		if s.tracing != nil || len(after) != 0 {
			a.mu.Unlock()
			s.mu.Unlock()
			if s.tracing != nil {
				a.emitWorkEvent(ctx, task.id, diagnosticEvent{
					Kind: tracing.EventTaskEnd, Duration: time.Since(started), Usage: receipt.Result.Usage.Clone(),
					ModelCalls: receipt.Result.ModelCalls, ToolCalls: receipt.Result.ToolCalls, Err: receipt.Err,
				})
				taskSpan.End(tracing.Result{Outcome: tracing.Outcome(receipt.Err), Measurements: measurements})
			}
			for _, callback := range after {
				callback(TaskResultContext{
					TaskContext: TaskContext{Context: ctx, Agent: a.agentMetadataSnapshot(definition)},
					TaskReceipt: receipt.clone(),
				})
			}
			s.mu.Lock()
			a.mu.Lock()
		}
		if a.state.live() {
			a.setStateLocked(exitState)
		}
		a.telemetry.FinishTask(receipt.Result.ModelCalls, receipt.Result.ToolCalls)
		a.finishTaskLocked(task, receipt)
		a.finishActivityLocked(AgentActivityFinishingTask)
		// Keep admission closed until the parent's delivery boundary has recorded
		// the answer. Task completion itself never waits on that boundary.
		var endAction agentctx.RunEndAction
		if task.runEnd != agentctx.RunEndIdle && a.state.live() {
			endAction = task.runEnd
		}
		waitForDelivery := endAction != "" && a.parentID != "" && receipt.Result.Text != ""
		if waitForDelivery {
			a.setStateLocked(AgentRetiring)
		}
		a.mu.Unlock()
		if a.parentID != "" {
			if parent := s.agentIndex[a.parentID]; parent != nil && receipt.Result.Text != "" {
				parent.mu.Lock()
				if !parent.state.Deleting() {
					parent.workQueue.completions = append(parent.workQueue.completions, background.Completion{
						ID: a.id, Kind: work.AgentKind, Name: info.Name,
						Text: receipt.Result.Text, EndSource: endAction,
					})
				}
				parent.mu.Unlock()
			}
		}
		if !waitForDelivery {
			s.endAfterTaskLocked(a, endAction)
		}
		close(task.done)
		s.mu.Unlock()
		s.signal()
	}()
	s.notifyObservers()
	return task, nil
}

func (s *sessionRuntime) schedule() {
	defer s.inFlightWork.Done()
	defer s.signalIdleChange()
	s.scheduler.Run(s.ctx, s.hibernation.IdleTimeout, s.scheduleAgents, s.hibernateIdle)
}

func (s *sessionRuntime) scheduleAgents() {
	s.mu.Lock()
	agents := append([]*Session(nil), s.agents...)
	s.mu.Unlock()
	for _, a := range agents {
		s.scheduleAgent(a)
	}
}

func (s *sessionRuntime) scheduleAgent(a *Session) {
	s.mu.Lock()
	a.mu.Lock()
	inboxPending := a.inboxCanWakeLocked()
	eligible := !a.busyLocked() && a.schedulableLocked()
	if eligible {
		a.beginExclusiveLocked(AgentProcessingQueue)
		a.startActivityLocked(AgentActivityProcessingQueue)
		a.lifecycle.InFlight.Add(1)
		s.inFlightWork.Add(1)
	}
	a.mu.Unlock()
	s.mu.Unlock()
	if !eligible {
		return
	}
	go s.deliverScheduled(a, inboxPending)
}

// queuedLocked reports whether operations, completions, or inbox messages wait.
func (a *Session) queuedLocked() bool {
	return len(a.workQueue.pending) != 0 || a.recordableLocked() || a.inboxCanWakeLocked()
}

// recordableLocked reports whether completions wait to be recorded and the last
// attempt to record them did not fail. agent.mu is held.
func (a *Session) recordableLocked() bool {
	return !a.workQueue.unrecordable && a.nextCompletionLocked() >= 0
}

// eligibleForWorkLocked reports whether the agent may be given work of its own. The
// root always may; a child may once its first task was admitted. agent.mu is held.
func (a *Session) eligibleForWorkLocked() bool { return a.hasAssignmentLocked() || a.parentID == "" }

// resumableLocked reports whether the agent may run tasks on its own: it has
// started, has not failed, and was not stopped by a task cancellation.
// agent.mu is held.
func (a *Session) resumableLocked() bool {
	return a.baseStateLocked().resumable(a.parentID == "")
}

// schedulableLocked is the one answer to "does the scheduler have something it
// can do for this agent now". The scheduler reserves an agent only when it is
// true, and an idle wait keeps waiting while it is true for any agent it covers.
// agent.mu is held.
//
// Configuration that heads the queue is applied to any healthy agent, started
// or not. Queued input reaches a resumable agent, where it is
// either started or rejected. Completions are recorded for any started agent,
// and unread messages wake a resumable one. Both need
// a valid conversation to make progress.
func (a *Session) schedulableLocked() bool {
	if a.baseStateLocked().admit(actionSchedule) != nil || a.lifecycleErrorLocked(agentFirst) != nil || !a.queuedLocked() {
		return false
	}
	work := scheduler.Work{
		AssignedOrRoot:     a.eligibleForWorkLocked(),
		Resumable:          a.resumableLocked(),
		Failed:             a.baseStateLocked() == AgentFailed,
		ConfigurationFirst: a.configurationFirstLocked(),
		Pending:            len(a.workQueue.pending) > 0,
		Completion:         a.recordableLocked(),
		Inbox:              a.inboxCanWakeLocked(),
	}
	return work.Ready(func() bool { return a.conversation.history.validate() == nil })
}

// deliverScheduled owns the agent reservation and joins both owner lifetimes.
func (s *sessionRuntime) deliverScheduled(a *Session, inboxPending bool) {
	defer s.inFlightWork.Done()
	defer a.lifecycle.InFlight.Done()
	if err := a.wake(a.lifecycle.Context); err != nil {
		a.mu.Lock()
		a.finishExclusiveLocked(AgentProcessingQueue)
		a.finishActivityLocked(AgentActivityProcessingQueue)
		a.mu.Unlock()
		s.signalIdleChange()
		return
	}
	idleUpdates, idleErr := a.applyIdleUpdates(a.lifecycle.Context)
	if err := idleErr; err != nil {
		a.mu.Lock()
		a.failLocked()
		a.rejectPending(err)
		a.mu.Unlock()
	}
	// The scheduling reservation excludes tasks and context editors during delivery.
	a.mu.Lock()
	historyErr := a.conversation.history.validate()
	valid := historyErr == nil
	record := a.recordableLocked() && valid
	runnable := a.lifecycleErrorLocked(agentFirst) == nil && a.resumableLocked() && valid
	localWork := len(a.workQueue.pending) > 0 || a.recordableLocked()
	checkInbox := inboxPending && runnable && !localWork
	a.mu.Unlock()
	completed := false
	if record {
		var err error
		completed, err = a.drainCompletions(a.lifecycle.Context)
		if err != nil {
			a.mu.Lock()
			a.failLocked()
			// The sink or transcript that refused the record refuses it again; only
			// this agent's own shutdown is worth another attempt, made at teardown.
			a.workQueue.unrecordable = a.lifecycle.Context.Err() == nil
			a.rejectPending(a.interruptionLocked())
			a.mu.Unlock()
		}
	}
	delivered := 0
	if checkInbox {
		var err error
		delivered, err = a.deliverBatch(a.lifecycle.Context, "", IdleWakeupDelivery, false)
		if err != nil && a.lifecycle.Context.Err() == nil {
			if a.runtime.tracing != nil {
				a.emitWorkEvent(a.lifecycle.Context, "", diagnosticEvent{Kind: tracing.EventSchedulingFailed, Err: err})
			}
		}
	}
	a.mu.Lock()
	if completed || delivered > 0 {
		historyErr = a.conversation.history.validate()
		valid = historyErr == nil
	}
	hasInput := false
	for _, p := range a.workQueue.pending {
		if p.operation.Update == nil && p.operation.reload == nil {
			hasInput = true
			break
		}
	}
	savedInput := completed || delivered > 0
	needTask := a.lifecycleErrorLocked(agentFirst) == nil && a.resumableLocked() && (savedInput || hasInput && !a.configurationFirstLocked())
	a.mu.Unlock()
	var taskID string
	var allocationErr error
	if needTask && valid {
		taskID, allocationErr = s.NewID(a.lifecycle.Context, "task")
	}
	s.mu.Lock()
	a.mu.Lock()
	open := a.lifecycleErrorLocked(agentFirst) == nil
	if allocationErr != nil && open {
		a.failLocked()
		a.rejectPending(allocationErr)
	}
	if taskID != "" && open && a.resumableLocked() && (savedInput || !a.configurationFirstLocked() && len(a.workQueue.pending) > 0) {
		if _, err := s.startTaskLocked(a, nil, taskID, nil, savedInput); err != nil {
			a.failLocked()
			a.rejectPending(err)
		}
	}
	a.finishExclusiveLocked(AgentProcessingQueue)
	a.finishActivityLocked(AgentActivityProcessingQueue)
	if needTask && historyErr != nil {
		a.rejectPending(historyErr)
	}
	retry := !a.busyLocked() && a.schedulableLocked()
	a.mu.Unlock()
	s.mu.Unlock()
	for _, p := range idleUpdates {
		close(p.handle.done)
	}
	if allocationErr != nil && a.lifecycle.Context.Err() == nil {
		if a.runtime.tracing != nil {
			a.emitWorkEvent(a.lifecycle.Context, "", diagnosticEvent{Kind: tracing.EventSchedulingFailed, Err: allocationErr})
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
	s.scheduler.Signal()
}

func (s *sessionRuntime) signalIdleChange() {
	s.notifyObservers()
	s.scheduler.Notify()
}

// WaitIdle waits for current tasks, tools, and deliverable subtree operations.
func (a *Session) WaitIdle(ctx context.Context) error {
	if ctx == nil {
		return errNilContext
	}
	s := a.runtime
	for {
		changed := s.scheduler.Changed()
		s.mu.Lock()
		busy := false
		var wakeErr error
		for _, child := range s.agents {
			if !a.containsLocked(child) {
				continue
			}
			child.mu.Lock()
			ending := child.state.ending()
			waiting := child.busyLocked() || child.schedulableLocked()
			// A failed wake matters only while it keeps live work from being served.
			if waiting && !ending && child.conversation.sleeping && child.conversation.waking == nil && !child.state.exclusive() && child.conversation.residencyErr != nil {
				wakeErr = errors.Join(wakeErr, child.conversation.residencyErr)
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
			busy = busy || s.childrenPending.Pending() > 0
		}
		s.mu.Unlock()
		if wakeErr != nil {
			return wakeErr
		}
		if !busy {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-changed:
		}
	}
}
