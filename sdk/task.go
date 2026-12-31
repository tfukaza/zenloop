package sdk

import (
	"context"
	"encoding/json"
	"slices"
	"sync"

	"github.com/tfukaza/zenloop/sdk/internal/lifecycle"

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

func terminalStatus(err error, canceled bool) work.Status {
	if err == nil {
		return work.Completed
	}
	if canceled {
		return work.Canceled
	}
	return work.Failed
}

// sessionTask owns one stretch of execution and the latest result within a
// session. Its identity stays inside the executor and diagnostic events.
type sessionTask struct {
	traceReady    chan struct{}
	traceIdentity tracing.SpanContext
	runEnd        agentctx.RunEndAction
	ctx           context.Context
	owner         *Session
	info          work.Info
	id            string
	cancel        context.CancelFunc
	done          chan struct{}
	mu            sync.Mutex
	result        SessionResult
	err           error
}

func (r *sessionTask) ID() string { return r.id }

func (r *sessionTask) AgentID() string { return r.info.AgentID }

func (r *sessionTask) Cancel() {
	r.mu.Lock()
	owner := r.owner
	r.mu.Unlock()
	if owner != nil {
		owner.mu.Lock()
		if owner.activeTaskLocked() == r {
			owner.stopTaskLocked(r)
		}
		owner.mu.Unlock()
		return
	}
	r.cancel()
}

func (r *sessionTask) Done() <-chan struct{} { return r.done }

func (r *sessionTask) Status() work.Status {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.info.Status
}

// Wait includes work consumed at text or structured completion boundaries.
// Wait cancellation affects only this waiter. Repeated waits return the retained
// result. On wait cancellation, no partial result is published.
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
	r.mu.Lock()
	defer r.mu.Unlock()
	result := r.result
	result = result.clone()
	return result, r.err
}

func (r *sessionTask) finish(result SessionResult, err error, canceled bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	result = result.clone()
	r.result, r.err = result, err
	r.owner = nil
	r.info.Status = terminalStatus(err, canceled)
}

// Snapshot returns background identity and retained execution status.
func (r *sessionTask) Snapshot() work.Info {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.info
}

// Stop requests cancellation of the current run and leaves the session available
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
	if a.state == lifecycle.Open {
		a.state = lifecycle.Stopping
	}
	task.cancel()
}

func (a *Session) runStatusLocked() work.Status {
	if task := a.currentTask; task != nil {
		return task.Status()
	}
	return ""
}

// activeTaskLocked returns the task only while it owns execution.
func (a *Session) activeTaskLocked() *sessionTask {
	if task := a.currentTask; a.runStatusLocked() == work.Running {
		return task
	}
	return nil
}

// Wait waits for the current run and the session's subtree to settle. It returns
// the latest result available in this session. Canceling ctx affects the wait.
func (a *Session) Wait(ctx context.Context) (SessionResult, error) {
	if ctx == nil {
		return SessionResult{}, errNilContext
	}
	a.mu.Lock()
	task := a.currentTask
	a.mu.Unlock()
	if task == nil {
		if a.Snapshot().Status == AgentDeleted {
			return SessionResult{}, ErrAgentDeleted
		}
		return SessionResult{}, ErrNotStarted
	}
	if err := a.WaitIdle(ctx); err != nil {
		return SessionResult{}, err
	}
	a.mu.Lock()
	task = a.currentTask
	a.mu.Unlock()
	if task == nil {
		return SessionResult{}, ErrAgentDeleted
	}
	return task.Wait(ctx)
}
