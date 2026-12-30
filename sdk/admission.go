package sdk

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/tfukaza/zenloop/sdk/internal/identity"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tracing"
	"github.com/tfukaza/zenloop/sdk/work"
)

// Start admits an assignment, reenables a canceled agent, and starts any
// prepared descendants that have yet to run, waking any that hibernated.
// Children run concurrently; this session waits for every participating child before
// its first model call. Completed children are not restarted. A direct child start
// requires its parent to have started; otherwise it returns ErrParentNotStarted.
// Busy, failed, or closed sessions reject admission without starting work.
func (a *Session) Start(message string) error { return a.StartInput(UserMessage{Text: message}) }

// StartAssignment admits a host-supervised assignment and returns its exact
// task handle. It can start a prepared child of an idle host coordinator.
func (a *Session) StartAssignment(message string) (*Task, error) {
	return a.admitInput(UserMessage{Text: message}, true)
}

// StartInput starts an assignment with independently owned multipart input.
func (a *Session) StartInput(v UserMessage) error {
	_, err := a.StartInputTask(v)
	return err
}

// StartInputTask starts a multipart assignment and returns its exact handle.
func (a *Session) StartInputTask(v UserMessage) (*Task, error) { return a.admitInput(v, false) }

// UserMessage supplies either text or ordered multipart input.
type UserMessage struct {
	Text    string              `json:"text,omitempty"`
	Content []model.ContentPart `json:"content,omitempty"`
}

func (v UserMessage) freeze() (UserMessage, int, error) {
	if v.Text != "" && v.Content != nil {
		return v, 0, fmt.Errorf("text and content are mutually exclusive")
	}
	v.Content = slices.Clone(v.Content)
	n := len(v.Text)
	for _, p := range v.Content {
		if !p.Image.Empty() && p.Text != "" {
			return v, 0, fmt.Errorf("content part cannot contain text and image")
		}
		n += len(p.Text) + p.Image.Len()
	}
	return v, n, nil
}

func (a *Session) admitInput(input UserMessage, supervised bool) (_ *Task, err error) {
	input, inputBytes, err := input.freeze()
	if err != nil {
		return nil, err
	}
	message := input.Text
	if input.Content != nil {
		message = model.ContentText(input.Content)
	}
	if err := a.lifecycleError(agentFirst); err != nil {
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
		started, ended, failed := parent.started, parent.lifecycleErrorLocked(agentFirst), parent.failed
		parent.mu.Unlock()
		if ended != nil {
			return nil, ended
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
	var sleeping []*Session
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
		if node.sleeping {
			sleeping = append(sleeping, node)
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
	// The scheduling reservation keeps a woken node awake until its task starts.
	reservationErr := wakeAll(sleeping)
	for _, node := range prepared {
		if reservationErr != nil {
			break
		}
		id, err := s.NewID(node.ctx, "task")
		if err != nil {
			reservationErr = node.admissionError(err, agentFirst)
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
	// A submit or idle waiter may have observed the reservation while nodes woke
	// and IDs were allocated.
	defer func() {
		if err != nil {
			s.signal()
		}
	}()
	if reservationErr != nil {
		return nil, reservationErr
	}
	if a.parentID != "" {
		parent := s.agentIndex[a.parentID]
		if parent == nil {
			return nil, ErrParentNotStarted
		}
		parent.mu.Lock()
		ended, failed := parent.lifecycleErrorLocked(agentFirst), parent.failed
		parent.mu.Unlock()
		if ended != nil {
			return nil, ended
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
		size := len(instruction)
		op := Operation{Input: &UserMessage{Text: instruction}, Urgency: messaging.Urgent}
		if node == a {
			size = inputBytes
			op = Operation{Input: &input, Urgency: messaging.Urgent}
		}
		handle := &OperationHandle{done: make(chan struct{})}
		if s.checkpoint != nil {
			op.Checkpoint = true
			handle.id = OperationID(identity.Opaque())
		}
		pending := pendingOperation{operation: op, handle: handle, bytes: size}
		node.pending = append(node.pending, pending)
		node.pendingBytes += size
		var parentCtx context.Context
		if parent := s.agentIndex[node.parentID]; parent != nil {
			if task := admitted[parent]; task != nil {
				parentCtx = task.ctx
			}
		}
		receipt := operationCheckpoint(node.id, pending, ids[node], OperationPending, nil)
		task, err := s.startTaskLocked(node, parentCtx, "", ids[node], receipt)
		if err != nil {
			node.pending = node.pending[:len(node.pending)-1]
			node.pendingBytes -= size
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

// reservedLocked reports whether a task, a context editor, or a scheduling or
// delivery reservation currently owns the agent. agent.mu is held.
func (a *Session) reservedLocked() bool {
	return a.active != nil || a.editing != nil || a.scheduling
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
	if a.reservedLocked() || need.conversation && a.sleeping || need.emptyQueue && len(a.pending) > 0 {
		return ErrBusy
	}
	if a.failed {
		return ErrAgentFailed
	}
	if need.resumed && a.suppressResume {
		return ErrAgentStopped
	}
	return nil
}

// startErrorLocked requires session.mu followed by agent.mu.
func (a *Session) startErrorLocked(message string) error {
	s := a.session
	if err := a.idleAdmissionErrorLocked(idleAdmission{order: agentFirst, emptyQueue: true}); err != nil {
		return err
	}
	if len(message) > s.limits.MaxBytes-a.pendingBytes || len(a.pending) >= s.limits.MaxPending {
		return messaging.ErrFull
	}
	if a.parentID != "" && s.runningSubagents >= s.workLimits.MaxSubagentTasks {
		return ErrWorkCapacity
	}
	return a.history.validate()
}

// wakeAll restores each hibernated agent that a Start admits, the started agent
// included, after admission limits have passed. A failure leaves the agents
// woken before it resident. It holds neither admission lock.
func wakeAll(sleeping []*Session) error {
	for _, node := range sleeping {
		if err := node.wake(node.ctx); err != nil {
			return node.admissionError(err, agentFirst)
		}
	}
	return nil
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
		started := &TaskCheckpoint{Info: info}
		if err := s.commitCheckpoint(Checkpoint{Agent: &agent, Task: started, Operation: operation}); err != nil {
			return nil, err
		}
	}
	ctx, cancel := context.WithCancel(a.ctx)
	var stop func() bool
	if parentCtx != nil {
		stop = context.AfterFunc(parentCtx, cancel)
	}
	task := &Task{traceReady: make(chan struct{}), deleteOnEnd: a.parameters.DeleteOnTaskEnd, id: id, agentID: a.id, sessionID: s.id, cancel: cancel, ctx: ctx, owner: a, done: make(chan struct{}), info: info}
	for node := a; node != nil; node = s.agentIndex[node.parentID] {
		task.ancestors = append(task.ancestors, node.id)
	}
	a.active = task
	a.awaitAssignment = false
	a.started = true
	a.tasks = append(a.tasks, task)
	s.tasks = append(s.tasks, task)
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
		defer func() { taskSpan.End(tracing.Result{Outcome: tracing.Outcome(traceErr), Measurements: measurements}) }()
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
			s.tracing.Emit(ctx, tracing.Event{Kind: tracing.EventTaskChildWait, Attributes: map[string]string{"agent_id": a.id, "task_id": task.id, "outcome": tracing.Outcome(ctx.Err())}, Measurements: map[string]float64{"task.child_wait.duration": time.Since(childWaitStarted).Seconds()}})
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
		taskSpan.End(tracing.Result{Outcome: tracing.Outcome(err), Measurements: measurements})
		cancel()
		if stop != nil {
			stop()
		}
		s.mu.Lock()
		a.mu.Lock()
		a.failed = a.failed || (err != nil && !canceled)
		a.active = nil
		a.liveNotices = slices.DeleteFunc(a.liveNotices, func(n *SystemNotice) bool { return n.spec.TaskID == task.id })
		if canceled {
			a.suppressResume = true
		}
		if err != nil {
			a.rejectPending(a.interruptionLocked())
		}
		if s.checkpoint != nil {
			agent := a.agentCheckpointLocked()
			finalInfo := info
			finalInfo.Status = terminalStatus(err, canceled)
			outcome := &TaskCheckpoint{Info: finalInfo, Result: result.clone()}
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
				if !parent.teardown.Deleting() && (parent.started || !task.supervised) {
					parent.completions = append(parent.completions, completion{id: task.id, kind: work.AgentKind, name: task.info.Name, status: terminalStatus(err, canceled), text: result.Text, err: err})
				}
				parent.mu.Unlock()
			}
		}
		if task.deleteOnEnd {
			s.deleteAgentLocked(a)
		}
		task.finish(result, err, canceled)
		s.mu.Unlock()
		s.signal()
	}()
	s.notifyObservers()
	return task, nil
}
