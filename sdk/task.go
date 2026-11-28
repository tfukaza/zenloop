package sdk

import (
	"context"
	"errors"
	"github.com/tfukaza/zenloop/sdk/tracing"
	"slices"
	"sync"

	"github.com/tfukaza/zenloop/sdk/work"
)

func terminalStatus(err error, canceled bool) work.Status {
	if err == nil {
		return work.Completed
	}
	if canceled {
		return work.Canceled
	}
	return work.Failed
}

var errNilContext = errors.New("backend context is required")

type TaskStatus string

const (
	TaskRunning     TaskStatus = "running"
	TaskCompleted   TaskStatus = "completed"
	TaskCanceled    TaskStatus = "canceled"
	TaskFailed      TaskStatus = "failed"
	TaskInterrupted TaskStatus = "interrupted"
)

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
	status        TaskStatus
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

func (r *Task) Status() TaskStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.status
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
	r.status = taskStatus(err, canceled)
	close(r.done)
}

func (r TaskResult) clone() TaskResult {
	r.Usage = r.Usage.Clone()
	r.Output = slices.Clone(r.Output)
	return r
}

// Snapshot returns background identity and retained execution status.
func (r *Task) Snapshot() work.Info {
	r.mu.Lock()
	defer r.mu.Unlock()
	v := r.info
	switch r.status {
	case TaskCompleted:
		v.Status = work.Completed
	case TaskCanceled:
		v.Status = work.Canceled
	case TaskFailed:
		v.Status = work.Failed
	case TaskInterrupted:
		v.Status = work.Interrupted
	default:
		v.Status = work.Running
	}
	return v
}
