package sdk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
)

// BeforeTaskCallback validates an admitted task before its execution. An error
// fails the task; idle delivery may already have changed its history.
type BeforeTaskCallback func(TaskContext) error

// AfterTaskCallback observes the frozen terminal outcome before Wait completes.
// It runs even after cancellation and cannot change the outcome.
type AfterTaskCallback func(TaskResultContext)

// TaskContext identifies a task with an owned agent snapshot.
type TaskContext struct {
	context.Context
	Agent  *agentctx.Agent
	TaskID string
}

// TaskResultContext carries an owned result and its final classification.
// Err is the operation error; use Context.Err() for callback cancellation.
type TaskResultContext struct {
	TaskContext
	Result TaskResult
	Status TaskStatus
	Err    error
}

// AfterModelCallback observes a primary model attempt, including a BeforeModel
// rejection. It does not observe auxiliary calls made by application callbacks.
type AfterModelCallback func(ModelResultContext)

// ModelResultContext contains an owned response. Invoked distinguishes a rejected
// request from a provider call. Opaque provider replay remains immutable and shared.
type ModelResultContext struct {
	ModelRequestContext
	Response model.Response
	Invoked  bool
	Err      error
}

// BeforeToolCallback validates a prepared tool invocation before side effects.
// Errors become ordinary tool-error feedback; invalid calls never reach this hook.
type BeforeToolCallback func(ToolCallContext) error

// AfterToolCallback observes actual execution, including background completion.
// It runs before the result is published and may overlap other tool callbacks.
type AfterToolCallback func(ToolResultContext)

// ToolCallContext contains owned business arguments and invocation identity.
// WorkID is empty for foreground calls; TaskID is empty outside a task.
type ToolCallContext struct {
	context.Context
	Agent     *agentctx.Agent
	TaskID    string
	CallID    string
	ToolName  string
	WorkID    string
	Arguments json.RawMessage
}

// ToolResultContext carries owned output and the normalized execution error.
// Invoked is false when policy or cancellation prevented execution.
type ToolResultContext struct {
	ToolCallContext
	Result  json.RawMessage
	Invoked bool
	Err     error
}

func taskStatus(err error, canceled bool) TaskStatus {
	if err == nil {
		return TaskCompleted
	}
	if canceled {
		return TaskCanceled
	}
	return TaskFailed
}

func (a *Session) executeTask(ctx context.Context, task *Task, d *preparedDefinition) (result TaskResult, err error, canceled bool) {
	started := time.Now()
	a.emitWorkEvent(ctx, d, task.id, Event{Kind: TaskStart})
	for _, before := range d.callbacks.BeforeTask {
		if err = before(TaskContext{Context: ctx, Agent: a.agentContext(d), TaskID: task.id}); err != nil {
			err = fmt.Errorf("before task callback: %w", err)
			break
		}
	}
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if err == nil {
		result, err = a.execute(ctx, task)
	}
	canceled = ctx.Err() != nil
	if canceled {
		err = ctx.Err()
	}
	err = errors.Join(err, a.flushTranscript())
	if err != nil {
		result.Text, result.Output = "", nil
	}
	for _, after := range d.callbacks.AfterTask {
		after(TaskResultContext{
			TaskContext: TaskContext{Context: ctx, Agent: a.agentContext(d), TaskID: task.id},
			Result:      result.clone(), Status: taskStatus(err, canceled), Err: err,
		})
	}
	if len(d.callbacks.OnEvent) > 0 {
		a.emitWorkEvent(ctx, d, task.id, Event{Kind: TaskEnd, Duration: time.Since(started), Usage: result.Usage.Clone(), Err: err})
	}
	return result, err, canceled
}

func (a *Session) generate(ctx context.Context, d *preparedDefinition, taskID string, call int, request *PreparedRequest, start func()) (response model.Response, err error, invoked bool) {
	if len(d.callbacks.AfterModel) > 0 {
		defer func() {
			for _, after := range d.callbacks.AfterModel {
				snapshot := response
				snapshot.Message = response.Message
				snapshot.Usage = response.Usage.Clone()
				snapshot.Metadata = response.Metadata.Clone()
				if response.InputTokenCount != nil {
					v := *response.InputTokenCount
					snapshot.InputTokenCount = &v
				}
				after(ModelResultContext{
					ModelRequestContext: ModelRequestContext{
						Context: ctx, Agent: a.agentContext(d), TaskID: taskID, ModelCall: call, Request: request,
					},
					Response: snapshot, Invoked: invoked, Err: err,
				})
			}
		}()
	}
	for _, before := range d.callbacks.BeforeModel {
		if err = before(ModelRequestContext{Context: ctx, Agent: a.agentContext(d), TaskID: taskID, ModelCall: call, Request: request}); err != nil {
			err = fmt.Errorf("before model callback: %w", err)
			break
		}
	}
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if err != nil {
		return response, err, false
	}
	start()
	invoked = true
	response, err = d.parameters.Model.Generate(ctx, request.request)
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if err == nil {
		err = validateResponse(response)
	}
	if err == nil && response.Message.ToolCalls().Len() > 0 {
		calls := make([]model.ToolCall, response.Message.ToolCalls().Len())
		for i, call := range response.Message.ToolCalls().All() {
			calls[i] = call
		}
		for i := range calls {
			id, allocationErr := a.session.ids.Next(ctx, calls[i].Name())
			if allocationErr != nil {
				return response, &identityAllocationError{err: fmt.Errorf("allocate tool identity: %w", allocationErr)}, invoked
			}
			calls[i] = calls[i].WithIdentity(id, calls[i].ID())
		}
		if err := ctx.Err(); err != nil {
			return response, &identityAllocationError{err: err}, invoked
		}
		response.Message = response.Message.WithToolCalls(calls)
	}
	return response, err, invoked
}

func (a *Session) executeTool(ctx context.Context, d *preparedDefinition, taskID, workID string, call model.ToolCall, implementation tool.Tool, args json.RawMessage) (data json.RawMessage, err error, canceled bool) {
	invoked := false
	arguments := args
	if len(d.callbacks.AfterTool) > 0 {
		arguments = slices.Clone(args)
	}
	callbackContext := func() ToolCallContext {
		return ToolCallContext{
			Context: ctx, Agent: a.agentContext(d), TaskID: taskID,
			CallID: call.ID(), ToolName: call.Name(), WorkID: workID,
			Arguments: slices.Clone(arguments),
		}
	}
	if len(d.callbacks.AfterTool) > 0 {
		defer func() {
			for _, after := range d.callbacks.AfterTool {
				after(ToolResultContext{ToolCallContext: callbackContext(), Result: slices.Clone(data), Invoked: invoked, Err: err})
			}
		}()
	}
	for _, before := range d.callbacks.BeforeTool {
		if err = before(callbackContext()); err != nil {
			err = fmt.Errorf("before tool callback: %w", err)
			break
		}
	}
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if err != nil {
		return nil, err, ctx.Err() != nil
	}
	invoked = true
	data, err = executeTool(ctx, implementation, tool.Context{Context: ctx, Agent: a.agentContext(d), CallID: call.ID(), Files: a.session.files, Work: scopedWork{a}, IDs: a.session.ids}, args)
	return data, err, ctx.Err() != nil
}

// validateResponse rejects malformed primary output before observers or history see it.
func validateResponse(response model.Response) error {
	if response.Message.Role() != model.Assistant || response.Message.ToolResults().Len() != 0 {
		return fmt.Errorf("%w: expected assistant output without tool results", ErrInvalidResponse)
	}
	switch response.StopReason {
	case model.Complete:
		if response.Message.ToolCalls().Len() > 0 {
			return fmt.Errorf("%w: unexpected tool calls", ErrInvalidResponse)
		}
	case model.ToolCalls:
		return validateCalls(response.Message.ToolCalls())
	case model.OutputLimit, model.Refusal, model.Blocked:
		if response.Message.ToolCalls().Len() > 0 {
			return validateCalls(response.Message.ToolCalls())
		}
	default:
		return fmt.Errorf("%w: unknown stop reason %q", ErrInvalidResponse, response.StopReason)
	}
	return nil
}

// Clients returns the invoking agent's immutable provider client registry.
func (c TaskContext) Clients() *model.ClientSet { return c.Agent.Clients() }

// Clients returns the invoking agent's immutable provider client registry.
func (c ToolCallContext) Clients() *model.ClientSet { return c.Agent.Clients() }
