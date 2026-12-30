package sdk

import (
	"context"
	"encoding/json"
	"slices"
	"sync"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tracing"
	"github.com/tfukaza/zenloop/sdk/work"
)

// TaskResult contains the accepted answer and accumulated task statistics.
// Output is validated JSON for structured agents and nil otherwise. Text contains
// the same JSON in structured mode. Failed tasks publish neither answer field.
type TaskResult struct {
	Output     json.RawMessage  `json:"output,omitempty"`
	Text       string           `json:"text"`
	Usage      model.Usage      `json:"usage"`
	ModelCalls int              `json:"model_calls"`
	ToolCalls  int              `json:"tool_calls"`
	StopReason model.StopReason `json:"stop_reason,omitempty"`
}

func (r TaskResult) clone() TaskResult {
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

// Task is a series of turns ending when queues are empty and completion is
// allowed, or when execution fails or is canceled.
// A turn is one LLM call, its output, and its complete requested tool batch.
// Task retains its outcome independently of subsequent tasks.
// Cancel requests stopping; Done/Wait establish that execution has fully stopped.
// Do not copy a Task.
type Task struct {
	supervised    bool
	traceReady    chan struct{}
	traceIdentity tracing.SpanContext
	deleteOnEnd   bool
	ctx           context.Context
	owner         *Session
	info          work.Info
	id            string
	ancestors     []string
	agentID       string
	sessionID     string
	cancel        context.CancelFunc
	done          chan struct{}
	mu            sync.Mutex
	result        TaskResult
	err           error
}

func (r *Task) ID() string { return r.id }

func (r *Task) AgentID() string { return r.agentID }

// SessionID identifies the shared root runtime, including for child assignments.
// AgentID identifies the particular conversation that executed this task.
func (r *Task) SessionID() string { return r.sessionID }

func (r *Task) Cancel() {
	r.mu.Lock()
	owner := r.owner
	r.mu.Unlock()
	if owner != nil {
		owner.mu.Lock()
		if owner.active == r {
			owner.suppressResume = true
		}
		owner.mu.Unlock()
	}
	r.cancel()
}

func (r *Task) Done() <-chan struct{} { return r.done }

func (r *Task) Status() work.Status {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.info.Status
}

// Wait includes work consumed at text or structured completion boundaries.
// Wait cancellation affects only this waiter. Repeated waits return the retained
// result. On wait cancellation, no partial result is published.
func (r *Task) Wait(ctx context.Context) (TaskResult, error) {
	select {
	case <-r.done:
	default:
		select {
		case <-r.done:
		case <-ctx.Done():
			return TaskResult{}, ctx.Err()
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	result := r.result
	result = result.clone()
	return result, r.err
}

func (r *Task) finish(result TaskResult, err error, canceled bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	result = result.clone()
	r.result, r.err = result, err
	r.owner = nil
	r.info.Status = terminalStatus(err, canceled)
	close(r.done)
}

// Snapshot returns background identity and retained execution status.
func (r *Task) Snapshot() work.Info {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.info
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

// Tasks returns retained handles in admission order, including the active task.
func (a *Session) Tasks() []*Task {
	s := a.session
	s.mu.Lock()
	defer s.mu.Unlock()
	var tasks []*Task
	for _, task := range s.tasks {
		for _, id := range task.ancestors {
			if id == a.id {
				tasks = append(tasks, task)
				break
			}
		}
	}
	return tasks
}
