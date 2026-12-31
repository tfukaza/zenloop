package sdk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/tfukaza/zenloop/sdk/internal/background"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tracing"
	"github.com/tfukaza/zenloop/sdk/work"
)

// WorkLimits bounds simultaneous background tools and running subagents.
// Zero values select four tools and sixteen subagents.
type WorkLimits struct {
	MaxBackgroundTools int
	MaxSubagents       int
}

func (l WorkLimits) resolve() (WorkLimits, error) {
	if l.MaxBackgroundTools == 0 {
		l.MaxBackgroundTools = 4
	}
	if l.MaxSubagents == 0 {
		l.MaxSubagents = 16
	}
	if l.MaxBackgroundTools < 1 || l.MaxSubagents < 1 {
		return l, fmt.Errorf("work limits must be positive")
	}
	return l, nil
}

// ToolRun retains a background tool's outcome. Wait deadlines affect waiting only.
type ToolRun struct {
	mu     sync.Mutex
	info   work.Info
	done   chan struct{}
	cancel context.CancelFunc
	data   tool.Result
	err    error
}

func (r *ToolRun) ID() string { return r.info.ID }

func (r *ToolRun) Done() <-chan struct{} { return r.done }

func (r *ToolRun) Cancel() { r.cancel() }

func (r *ToolRun) Snapshot() work.Info { r.mu.Lock(); defer r.mu.Unlock(); return r.info }

func (r *ToolRun) Status() work.Status { return r.Snapshot().Status }

func (r *ToolRun) Wait(ctx context.Context) (tool.Result, error) {
	if ctx == nil {
		return tool.Result{}, errNilContext
	}
	select {
	case <-r.done:
	case <-ctx.Done():
		return tool.Result{}, ctx.Err()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.data.Clone(), r.err
}

// Background returns owned snapshots of work directly invoked by this agent.
func (a *Session) Background() []work.Info { return scopedWork{a}.List() }

// runningBackground returns the directly invoked work still in progress.
func (a *Session) runningBackground() []work.Info {
	var running []work.Info
	for _, info := range a.Background() {
		if info.Status == work.Running || AgentState(info.State) == AgentRunning {
			running = append(running, info)
		}
	}
	return running
}

// childWork binds a wait to the run observed at lookup, using the child's
// session identity. It is never retained in the runtime's tool registry.
type childWork struct {
	child *Session
	run   *sessionTask
}

func (h childWork) ID() string            { return h.child.id }
func (h childWork) Done() <-chan struct{} { return h.run.Done() }
func (h childWork) Snapshot() work.Info {
	h.child.mu.Lock()
	defer h.child.mu.Unlock()
	return h.snapshotLocked()
}

func (h childWork) snapshotLocked() work.Info {
	info := h.run.info
	info.State = string(h.child.state)
	select {
	case <-h.run.done:
		if h.run.receipt.Err != nil && !errors.Is(h.run.receipt.Err, ErrResultUnavailable) {
			info.Error = h.run.receipt.Err.Error()
		}
	default:
	}
	return info
}
func (h childWork) Cancel() { h.run.Cancel() }

type scopedWork struct{ a *Session }

func (c scopedWork) List() []work.Info {
	s := c.a.runtime
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]work.Info, 0, len(c.a.backgroundToolRuns))
	for _, h := range c.a.backgroundToolRuns {
		out = append(out, h.Snapshot())
	}
	for _, child := range s.agents {
		if child.parentID != c.a.id {
			continue
		}
		child.mu.Lock()
		if task := child.latestTaskLocked(); task != nil {
			out = append(out, (childWork{child, task}).snapshotLocked())
		}
		child.mu.Unlock()
	}
	return out
}

func (c scopedWork) Lookup(id string) (work.Handle, bool) {
	s := c.a.runtime
	s.mu.Lock()
	defer s.mu.Unlock()
	if child := s.agentIndex[id]; child != nil && child.parentID == c.a.id {
		child.mu.Lock()
		defer child.mu.Unlock()
		if task := child.latestTaskLocked(); task != nil {
			return childWork{child, task}, true
		}
	}
	for _, h := range c.a.backgroundToolRuns {
		if h.ID() == id {
			return h, true
		}
	}
	return nil, false
}

// SetWorkLimits changes creation and background tool limits. Existing children
// remain in the tree and can still start runs.
func (a *Session) SetWorkLimits(l WorkLimits) error {
	s := a.runtime
	v, err := l.resolve()
	if err != nil {
		return &ConfigError{err}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closedLocked() {
		return ErrSessionClosed
	}
	s.workLimits = v
	s.signal()
	return nil
}

// StartTool admits a registered background-capable tool with business arguments.
// It does not append a model tool call; completion is delivered to this agent.
func (a *Session) StartTool(name string, args json.RawMessage) (run *ToolRun, err error) {
	defer func() {
		if err != nil {
			a.emitWorkEvent(a.lifecycle.Context, "", diagnosticEvent{Kind: tracing.EventToolRejected, Stage: "host", ToolName: name, Err: err})
		}
	}()
	if err := a.lifecycleError(agentFirst); err != nil {
		return nil, err
	}
	d := a.baselineDefinition()
	prepared, err := d.tools.PrepareBackground(name, args)
	if err != nil {
		return nil, err
	}
	id, err := a.runtime.NewID(a.lifecycle.Context, name)
	if err != nil {
		return nil, a.admissionError(err, agentFirst)
	}
	call := model.NewToolCall(model.ToolCallInput{ID: id, Name: name, Arguments: args})
	return a.startTool(d, call, prepared)
}

func (a *Session) startTool(d *preparedDefinition, call model.ToolCall, p tool.PreparedCall) (*ToolRun, error) {
	s := a.runtime
	s.mu.Lock()
	if err := a.lifecycleError(agentFirst); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	if s.runningTools >= s.workLimits.MaxBackgroundTools {
		s.mu.Unlock()
		return nil, ErrWorkCapacity
	}
	a.mu.Lock()
	task, admissionErr := a.activeTaskLocked(), a.state.admit(actionBackground)
	a.mu.Unlock()
	if admissionErr != nil {
		s.mu.Unlock()
		return nil, admissionErr
	}
	owner := a.lifecycle.Context
	if p.Options.Lifetime == work.RunLifetime {
		if task == nil {
			s.mu.Unlock()
			return nil, fmt.Errorf("run-lifetime tool requires an active session run")
		}
		owner = task.ctx
	}
	timeout := p.Options.Timeout
	if timeout == 0 {
		timeout = d.parameters.ToolTimeout
	}
	ctx, cancel := context.WithTimeout(owner, timeout)
	origin := ""
	if task != nil {
		origin = task.id
	}
	r := &ToolRun{info: work.Info{ID: call.ID(), Kind: work.ToolKind, Name: call.Name(), AgentID: a.id, InvokedByAgentID: a.id, Status: work.Running}, done: make(chan struct{}), cancel: cancel}
	if s.checkpoint != nil {
		record := &WorkCheckpoint{Info: r.info}
		if err := s.commitCheckpoint(Checkpoint{Work: record}); err != nil {
			cancel()
			s.mu.Unlock()
			return nil, err
		}
	}
	s.runningTools++
	s.work = append(s.work, r)
	a.backgroundToolRuns = append(a.backgroundToolRuns, r)
	s.inFlightWork.Add(1)
	a.lifecycle.InFlight.Add(1)
	s.mu.Unlock()
	s.signal()
	go func() {
		defer s.inFlightWork.Done()
		defer a.lifecycle.InFlight.Done()
		if task != nil {
			<-task.traceReady
			ctx = tracing.WithContext(ctx, task.traceIdentity)
		}
		started := time.Now()
		a.emitWorkEvent(ctx, origin, diagnosticEvent{Kind: tracing.EventWorkStart, WorkID: r.ID(), ToolName: call.Name(), CallID: call.ID()})
		text, err, canceled := a.executeTool(ctx, d, origin, r.ID(), call, p)
		a.emitWorkEvent(ctx, origin, diagnosticEvent{Kind: tracing.EventWorkEnd, WorkID: r.ID(), ToolName: call.Name(), CallID: call.ID(), Duration: time.Since(started), Err: err})
		cancel()
		status := work.Completed
		if err != nil {
			status = work.Failed
			if canceled {
				status = work.Canceled
			}
		}
		if s.checkpoint != nil {
			record := &WorkCheckpoint{Info: r.info, Result: text.Clone()}
			record.Info.Status = status
			if err != nil {
				record.Error = err.Error()
			}
			if checkpointErr := s.commitCheckpoint(Checkpoint{Work: record}); checkpointErr != nil {
				err = errors.Join(err, checkpointErr)
				status = work.Failed
			}
		}
		r.mu.Lock()
		r.data = text
		r.err = err
		r.info.Status = status
		r.mu.Unlock()
		s.mu.Lock()
		a.mu.Lock()
		if !a.state.Deleting() {
			a.workQueue.completions = append(a.workQueue.completions, background.Completion{ID: r.ID(), Kind: work.ToolKind, Name: call.Name(), Status: status, Data: text, Err: err})
		}
		a.mu.Unlock()
		s.runningTools--
		close(r.done)
		s.mu.Unlock()
		s.signal()
	}()
	return r, nil
}

func (a *Session) drainCompletions(ctx context.Context) (bool, error) {
	applied := false
	for {
		a.mu.Lock()
		i := a.nextCompletionLocked()
		if i < 0 {
			a.mu.Unlock()
			return applied, nil
		}
		c := a.workQueue.completions[i]
		wake := a.activeTaskLocked() != nil || c.Kind != work.AgentKind ||
			a.hasAssignmentLocked() && *a.configuration.baseline.parameters.ResumeOnChildReply
		a.mu.Unlock()
		if err := ctx.Err(); err != nil {
			return applied, err
		}
		if err := a.appendMessage(c.Message()); err != nil {
			return applied, err
		}
		a.mu.Lock()
		a.workQueue.completions = slices.Delete(a.workQueue.completions, i, i+1)
		if len(a.workQueue.completions) == 0 {
			a.workQueue.completions = nil
		}
		a.mu.Unlock()
		if c.EndSource != "" {
			s := a.runtime
			s.mu.Lock()
			if child := s.agentIndex[c.ID]; child != nil {
				s.endAfterTaskLocked(child, c.EndSource)
			}
			s.mu.Unlock()
		}
		applied = applied || wake
	}
}

// An unstarted child can receive results from its own children. Its other
// background work stays queued until its first run.
func (a *Session) nextCompletionLocked() int {
	if a.eligibleForWorkLocked() && len(a.workQueue.completions) != 0 {
		return 0
	}
	return slices.IndexFunc(a.workQueue.completions, func(c background.Completion) bool {
		return c.Kind == work.AgentKind
	})
}

func (a *Session) backgroundNotice() string {
	return background.Notice(a.runningBackground())
}
