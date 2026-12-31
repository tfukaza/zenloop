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
	"github.com/tfukaza/zenloop/sdk/internal/lifecycle"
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
	a.reserved = true
	a.startActivityLocked(AgentActivityPreparingTask)
	a.lifetime.InFlight.Add(1)
	s.inFlightWork.Add(1)
	a.mu.Unlock()
	s.mu.Unlock()
	defer a.lifetime.InFlight.Done()
	defer s.inFlightWork.Done()

	wakeErr := a.wake(a.lifetime.Context)
	var id string
	if wakeErr == nil {
		id, wakeErr = s.NewID(a.lifetime.Context, "task")
	}

	s.mu.Lock()
	a.mu.Lock()
	defer func() {
		a.reserved = false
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
	a.reserved = false
	if err := a.startErrorLocked(size); err != nil {
		return nil, err
	}
	if parent := s.agentIndex[a.parentID]; parent != nil {
		parent.mu.Lock()
		failed := parent.state == lifecycle.Failed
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
	a.delivery.pending = append(a.delivery.pending, pending)
	a.delivery.pendingBytes += size
	task, err := s.startTaskLocked(a, nil, id, operationCheckpoint(a.id, pending, OperationPending, nil), false)
	if err != nil {
		a.delivery.pending = a.delivery.pending[:len(a.delivery.pending)-1]
		a.delivery.pendingBytes -= size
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
	return ErrAgentFailed
}

// reservedLocked reports whether a task or another operation owns the conversation.
func (a *Session) reservedLocked() bool {
	return a.reserved || a.activeTaskLocked() != nil
}

// idleAdmission states what one host operation needs beyond an open, unreserved,
// healthy agent.
type idleAdmission struct {
	order fenceOrder
	// conversation is set by operations that read or write history, which a
	// hibernated agent cannot serve until it is awake.
	conversation bool
	// emptyQueue is set by Start, whose instruction must not overtake queued work.
	emptyQueue bool
	// resumed is set by delivery, which a stopped agent refuses until Start.
	resumed bool
}

// idleAdmissionErrorLocked is the one rule for operations that need an idle
// agent: ended, then busy, then failed, then stopped. agent.mu is held.
func (a *Session) idleAdmissionErrorLocked(need idleAdmission) error {
	if err := a.lifecycleErrorLocked(need.order); err != nil {
		return err
	}
	if a.state == lifecycle.Retiring || a.reservedLocked() || need.conversation && a.conversation.sleeping || need.emptyQueue && len(a.delivery.pending) > 0 {
		return ErrBusy
	}
	if a.state == lifecycle.Failed {
		return ErrAgentFailed
	}
	if need.resumed && a.state == lifecycle.Stopped {
		return ErrAgentStopped
	}
	return nil
}

// startErrorLocked requires session.mu followed by agent.mu.
func (a *Session) startErrorLocked(size int) error {
	if err := a.idleAdmissionErrorLocked(idleAdmission{order: agentFirst, emptyQueue: true}); err != nil {
		return err
	}
	if size > a.runtime.limits.MaxBytes-a.delivery.pendingBytes || len(a.delivery.pending) >= a.runtime.limits.MaxPending {
		return messaging.ErrFull
	}
	return a.conversation.history.validate()
}

// startTaskLocked requires runtime.mu followed by the target agent.mu.
func (s *sessionRuntime) startTaskLocked(a *Session, parentCtx context.Context, id string, operation *OperationCheckpoint, delivered bool) (*sessionTask, error) {
	info := work.Info{ID: a.id, Kind: work.AgentKind, Name: a.definition.baseline.name, AgentID: a.id, InvokedByAgentID: a.parentID, Status: work.Running}
	if s.checkpoint != nil {
		agent := a.agentCheckpointLocked()
		if s.agentIndex[a.id] == nil {
			agent = a.creationCheckpointLocked()
		}
		agent.Status, agent.RunStatus = AgentRunning, work.Running
		if err := s.commitCheckpoint(Checkpoint{Agent: &agent, Operation: operation}); err != nil {
			return nil, err
		}
	}
	ctx, cancel := context.WithCancel(a.lifetime.Context)
	var stop func() bool
	if parentCtx != nil {
		stop = context.AfterFunc(parentCtx, cancel)
	}
	task := &sessionTask{traceReady: make(chan struct{}), runEnd: a.definition.baseline.parameters.RunEnd, id: id, cancel: cancel, ctx: ctx, owner: a, done: make(chan struct{}), info: info}
	a.currentTask = task
	a.delivery.awaitAssignment = false
	a.state = lifecycle.Open
	a.reserved = false
	s.inFlightWork.Add(1)
	a.lifetime.InFlight.Add(1)
	definition := a.definition.baseline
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
		defer a.lifetime.InFlight.Done()
		defer cancel()
		if stop != nil {
			defer stop()
		}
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
		defer func() { taskSpan.End(tracing.Result{Outcome: tracing.Outcome(traceErr), Measurements: measurements}) }()
		result, err, canceled := a.executeTask(ctx, task, definition, before, delivered)
		traceErr = err
		taskSpan.End(tracing.Result{Outcome: tracing.Outcome(err), Measurements: measurements})
		s.mu.Lock()
		a.mu.Lock()
		a.startActivityLocked(AgentActivityFinishingTask)
		exitState := a.state.AfterRun(err, canceled)
		a.runtimeContext.liveNotices = slices.DeleteFunc(a.runtimeContext.liveNotices, func(n *SystemNotice) bool { return n.spec.CurrentRun })
		if err != nil {
			a.rejectPending(a.interruptionLocked())
		}
		if s.checkpoint != nil {
			agent := a.agentCheckpointLocked()
			if !a.state.Deleting() {
				agent.Status = AgentStatus(exitState.Status(terminalStatus(err, canceled)))
			}
			agent.RunStatus = terminalStatus(err, canceled)
			if checkpointErr := s.commitCheckpoint(Checkpoint{Agent: &agent}); checkpointErr != nil {
				err = errors.Join(err, checkpointErr)
				result.Text, result.Output = "", nil
				a.failLocked()
				a.rejectPending(a.interruptionLocked())
			}
		}
		after := slices.Clip(definition.callbacks.AfterTask)
		for _, callbacks := range a.taskCallbackSetsLocked() {
			after = append(after, callbacks.AfterTask...)
		}
		if len(after) != 0 {
			a.mu.Unlock()
			s.mu.Unlock()
			for _, callback := range after {
				callback(TaskResultContext{
					TaskContext: TaskContext{Context: ctx, Agent: a.agentContext(definition)},
					Result:      result.clone(), Status: terminalStatus(err, canceled), Err: err,
				})
			}
			s.mu.Lock()
			a.mu.Lock()
		}
		if a.state.Live() {
			a.state = a.state.AfterRun(err, canceled)
		}
		a.telemetry.FinishTask(result.ModelCalls, result.ToolCalls)
		task.finish(result, err, canceled)
		a.finishActivityLocked(AgentActivityFinishingTask)
		// Keep admission closed until the parent's delivery boundary has recorded
		// the answer. Task completion itself never waits on that boundary.
		var endAction agentctx.RunEndAction
		if task.runEnd != agentctx.RunEndIdle && a.state.Live() {
			endAction = task.runEnd
		}
		waitForDelivery := endAction != "" && a.parentID != "" && result.Text != ""
		if waitForDelivery {
			a.state = lifecycle.Retiring
		}
		a.mu.Unlock()
		if a.parentID != "" {
			if parent := s.agentIndex[a.parentID]; parent != nil && result.Text != "" {
				parent.mu.Lock()
				if !parent.state.Deleting() {
					parent.delivery.completions = append(parent.delivery.completions, background.Completion{
						ID: a.id, Kind: work.AgentKind, Name: info.Name,
						Status: work.Completed, Text: result.Text, EndSource: endAction, RecordOnly: a.recordOnly,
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
	eligible := !a.reservedLocked() && a.schedulableLocked()
	if eligible {
		a.reserved = true
		a.startActivityLocked(AgentActivityProcessingQueue)
		a.lifetime.InFlight.Add(1)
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
	return len(a.delivery.pending) != 0 || a.recordableLocked() || a.inboxCanWakeLocked()
}

// recordableLocked reports whether completions wait to be recorded and the last
// attempt to record them did not fail. agent.mu is held.
func (a *Session) recordableLocked() bool {
	return !a.delivery.unrecordable && a.nextCompletionLocked() >= 0
}

// eligibleForWorkLocked reports whether the agent may be given work of its own. The
// root always may; a child may once its first task was admitted. agent.mu is held.
func (a *Session) eligibleForWorkLocked() bool { return a.hasAssignmentLocked() || a.parentID == "" }

// resumableLocked reports whether the agent may run tasks on its own: it has
// started, has not failed, and was not stopped by a task cancellation.
// agent.mu is held.
func (a *Session) resumableLocked() bool {
	return a.state == lifecycle.Open || a.state == lifecycle.Unassigned && a.parentID == ""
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
	if a.state == lifecycle.Retiring || a.lifecycleErrorLocked(agentFirst) != nil || !a.queuedLocked() {
		return false
	}
	work := scheduler.Work{
		AssignedOrRoot:     a.eligibleForWorkLocked(),
		Resumable:          a.resumableLocked(),
		Failed:             a.state == lifecycle.Failed,
		ConfigurationFirst: a.configurationFirstLocked(),
		Pending:            len(a.delivery.pending) > 0,
		Completion:         a.recordableLocked(),
		Inbox:              a.inboxCanWakeLocked(),
	}
	return work.Ready(func() bool { return a.conversation.history.validate() == nil })
}

// deliverScheduled owns the agent reservation and joins both owner lifetimes.
func (s *sessionRuntime) deliverScheduled(a *Session, inboxPending bool) {
	defer s.inFlightWork.Done()
	defer a.lifetime.InFlight.Done()
	if err := a.wake(a.lifetime.Context); err != nil {
		a.mu.Lock()
		a.reserved = false
		a.finishActivityLocked(AgentActivityProcessingQueue)
		a.mu.Unlock()
		s.signalIdleChange()
		return
	}
	idleUpdates, idleErr := a.applyIdleUpdates(a.lifetime.Context)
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
	localWork := len(a.delivery.pending) > 0 || a.recordableLocked()
	checkInbox := inboxPending && runnable && !localWork
	a.mu.Unlock()
	completed := false
	if record {
		var err error
		completed, err = a.drainCompletions(a.lifetime.Context)
		if err != nil {
			a.mu.Lock()
			a.failLocked()
			// The sink or transcript that refused the record refuses it again; only
			// this agent's own shutdown is worth another attempt, made at teardown.
			a.delivery.unrecordable = a.lifetime.Context.Err() == nil
			a.rejectPending(a.interruptionLocked())
			a.mu.Unlock()
		}
	}
	delivered := 0
	if checkInbox {
		var err error
		delivered, err = a.deliverBatch(a.lifetime.Context, "", IdleWakeupDelivery, false)
		if err != nil && a.lifetime.Context.Err() == nil {
			if a.runtime.tracing != nil {
				a.emitWorkEvent(a.lifetime.Context, "", diagnosticEvent{Kind: tracing.EventSchedulingFailed, Err: err})
			}
		}
	}
	a.mu.Lock()
	if completed || delivered > 0 {
		historyErr = a.conversation.history.validate()
		valid = historyErr == nil
	}
	hasInput := false
	for _, p := range a.delivery.pending {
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
		taskID, allocationErr = s.NewID(a.lifetime.Context, "task")
	}
	s.mu.Lock()
	a.mu.Lock()
	open := a.lifecycleErrorLocked(agentFirst) == nil
	if allocationErr != nil && open {
		a.failLocked()
		a.rejectPending(allocationErr)
	}
	if taskID != "" && open && a.resumableLocked() && (savedInput || !a.configurationFirstLocked() && len(a.delivery.pending) > 0) {
		if _, err := s.startTaskLocked(a, nil, taskID, nil, savedInput); err != nil {
			a.failLocked()
			a.rejectPending(err)
		}
	}
	a.reserved = false
	a.finishActivityLocked(AgentActivityProcessingQueue)
	if needTask && historyErr != nil {
		a.rejectPending(historyErr)
	}
	retry := !a.reservedLocked() && a.schedulableLocked()
	a.mu.Unlock()
	s.mu.Unlock()
	for _, p := range idleUpdates {
		close(p.handle.done)
	}
	if allocationErr != nil && a.lifetime.Context.Err() == nil {
		if a.runtime.tracing != nil {
			a.emitWorkEvent(a.lifetime.Context, "", diagnosticEvent{Kind: tracing.EventSchedulingFailed, Err: allocationErr})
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
			ending := child.state.Ending()
			waiting := child.reservedLocked() || child.schedulableLocked()
			// A failed wake matters only while it keeps live work from being served.
			if waiting && !ending && child.conversation.sleeping && child.conversation.waking == nil && !child.reserved && child.conversation.residencyErr != nil {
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
