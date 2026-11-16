package sdk

import (
	"context"
	"fmt"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
)

// TaskEndDecision permits completion by default. Continue requests another turn;
// Feedback then supplies optional request-only guidance, including empty text.
type TaskEndDecision struct {
	Continue bool
	Feedback string
}

// ReviewTaskResultCallback reviews a candidate after pending work is drained.
// Errors fail the task. It may submit work but must not wait on queued operations.
type ReviewTaskResultCallback func(TaskEndContext) (TaskEndDecision, error)

// TaskEndContext supplies owned agent/result snapshots and immutable history.
// Agent reflects the effective configuration that produced the candidate response.
// Result includes accumulated task statistics. Opaque provider replay is immutable
// and shared; editable construction inputs do not change runtime state.
type TaskEndContext struct {
	context.Context
	Agent    *agentctx.Agent
	TaskID   string
	Messages model.List[model.Message]
	Result   TaskResult
}

// taskBoundary processes one batch per source, admitting normal work when all is
// true. Invalid-only local batches are skipped without spending model calls.
func (a *Session) taskBoundary(ctx context.Context, task *Task, all bool, reason DeliveryReason) (bool, error) {
	for {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		completed, err := a.drainCompletions(ctx)
		if err != nil {
			return false, err
		}
		applied, err := a.applyOperations(ctx, task, all)
		if err != nil {
			return false, err
		}
		delivered, err := a.deliverBatch(ctx, task.id, reason, !all)
		if err != nil {
			return false, err
		}
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if completed || applied || delivered > 0 {
			return true, nil
		}
		if !all {
			return false, nil
		}
		a.mu.Lock()
		pending := len(a.pending) > 0 || len(a.completions) > 0
		a.mu.Unlock()
		if !pending {
			return false, nil
		}
	}
}

func (a *Session) tryEndTask(ctx context.Context, task *Task, definition *preparedDefinition, candidate TaskResult) (bool, *string, error) {
	work, err := a.taskBoundary(ctx, task, true, CompletionDelivery)
	if err != nil || work {
		return false, nil, err
	}
	callback := definition.callbacks.ReviewTaskResult
	if callback == nil {
		return true, nil, nil
	}
	candidate = candidate.clone()
	decision, err := callback(TaskEndContext{Context: ctx, Agent: a.agentContext(definition),
		TaskID: task.id, Messages: a.History(), Result: candidate})
	if ctx.Err() != nil {
		return false, nil, ctx.Err()
	}
	if err != nil {
		return false, nil, fmt.Errorf("review task result callback: %w", err)
	}
	var feedback *string
	if decision.Continue {
		feedback = &decision.Feedback
	}
	work, err = a.taskBoundary(ctx, task, true, CompletionDelivery)
	return !work && feedback == nil && err == nil, feedback, err
}

// Clients returns the invoking agent's immutable provider client registry.
func (c TaskEndContext) Clients() *model.ClientSet { return c.Agent.Clients() }
