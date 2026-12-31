package sdk

import (
	"context"
	"encoding/json"
	"slices"
	"sync/atomic"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tracing"
	"github.com/tfukaza/zenloop/sdk/work"
)

// SessionResult contains the accepted answer and usage for the latest session run.
// Output is validated JSON for structured agents and nil otherwise. Text contains
// the same JSON in structured mode. Failed runs publish neither answer field.
type SessionResult struct {
	Output     json.RawMessage  `json:"output,omitempty"`
	Text       string           `json:"text"`
	Usage      model.Usage      `json:"usage"`
	ModelCalls int              `json:"model_calls"`
	ToolCalls  int              `json:"tool_calls"`
	StopReason model.StopReason `json:"stop_reason,omitempty"`
}

func (r SessionResult) clone() SessionResult {
	r.Usage = r.Usage.Clone()
	r.Output = slices.Clone(r.Output)
	return r
}

// TaskReceipt is the immutable outcome of one assignment once the session
// has finished it. A receipt carries the result and any reason it ended early.
type TaskReceipt struct {
	TaskID string
	Result SessionResult
	Err    error
}

func (r TaskReceipt) clone() TaskReceipt {
	r.Result = r.Result.clone()
	return r
}

// sessionTask binds execution and waiters to one assignment. The owning
// session controls live transitions and publishes the final receipt once.
type sessionTask struct {
	traceReady    chan struct{}
	traceIdentity tracing.SpanContext
	runEnd        agentctx.RunEndAction
	ctx           context.Context
	owner         atomic.Pointer[Session]
	info          work.Info
	id            string
	cancel        context.CancelFunc
	done          chan struct{}
	receipt       TaskReceipt // Published by closing done.
}

func (r *sessionTask) ID() string { return r.id }

func (r *sessionTask) AgentID() string { return r.info.AgentID }

func (r *sessionTask) Cancel() {
	owner := r.owner.Load()
	if owner == nil {
		return
	}
	owner.mu.Lock()
	if owner.activeTask == r {
		owner.stopTaskLocked(r)
	}
	owner.mu.Unlock()
	owner.runtime.notifyObservers()
}

func (r *sessionTask) Done() <-chan struct{} { return r.done }

// Wait returns the retained receipt once the task is complete. Its context
// limits waiting only.
func (r *sessionTask) Wait(ctx context.Context) (SessionResult, error) {
	select {
	case <-r.done:
	default:
		select {
		case <-r.done:
		case <-ctx.Done():
			return SessionResult{}, ctx.Err()
		}
	}
	return r.receipt.Result.clone(), r.receipt.Err
}

// finishTaskLocked publishes the receipt under the session lock. Task
// completion is signaled after the result has been handed to the parent.
func (a *Session) finishTaskLocked(task *sessionTask, receipt TaskReceipt) {
	task.receipt = receipt.clone()
	task.owner.Store(nil)
	a.activeTask, a.finishedTask = nil, task
}

// Stop requests cancellation of the current task and leaves the session available
// for another Start. Use Cancel to shut down the session.
func (a *Session) Stop() {
	a.mu.Lock()
	if task := a.activeTaskLocked(); task != nil {
		a.stopTaskLocked(task)
	}
	a.mu.Unlock()
	a.runtime.notifyObservers()
}

func (a *Session) stopTaskLocked(task *sessionTask) {
	if a.state.admit(actionStop) != nil {
		return
	}
	if a.state == AgentRunning {
		a.setStateLocked(AgentStopping)
	}
	task.cancel()
}

func (a *Session) activeTaskLocked() *sessionTask { return a.activeTask }

func (a *Session) latestTaskLocked() *sessionTask {
	if a.activeTask != nil {
		return a.activeTask
	}
	return a.finishedTask
}

// Wait waits for the current task and the session's subtree to settle. It returns
// the latest result available in this session. Canceling ctx affects the wait.
func (a *Session) Wait(ctx context.Context) (SessionResult, error) {
	if ctx == nil {
		return SessionResult{}, errNilContext
	}
	a.mu.Lock()
	task := a.latestTaskLocked()
	a.mu.Unlock()
	if task == nil {
		if a.Snapshot().State == AgentDeleted {
			return SessionResult{}, ErrAgentDeleted
		}
		return SessionResult{}, ErrNotStarted
	}
	if err := a.WaitIdle(ctx); err != nil {
		return SessionResult{}, err
	}
	a.mu.Lock()
	task = a.latestTaskLocked()
	a.mu.Unlock()
	if task == nil {
		return SessionResult{}, ErrAgentDeleted
	}
	return task.Wait(ctx)
}
