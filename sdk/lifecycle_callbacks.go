package sdk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/tfukaza/zenloop/sdk/tracing"
	"github.com/tfukaza/zenloop/sdk/workspace"
	"slices"
	"strings"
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
	Result  tool.Result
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
	a.emitWorkEvent(ctx, task.id, diagnosticEvent{Kind: tracing.EventTaskStart})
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
	if a.session.tracing != nil {
		a.emitWorkEvent(ctx, task.id, diagnosticEvent{Kind: tracing.EventTaskEnd, Duration: time.Since(started), Usage: result.Usage.Clone(), Err: err})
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
		a.emitWorkEvent(ctx, taskID, diagnosticEvent{Kind: tracing.EventModelRejected, ModelCall: call, Err: err})
		return response, err, false
	}
	start()
	invoked = true
	modelAttributes := map[string]string{"model": d.parameters.Model.ModelID(), "purpose": "primary"}
	identity := model.IdentityOf(d.parameters.Model)
	modelAttributes["provider"] = identity.Provider
	modelAttributes["client"] = identity.Client
	if a.session.tracing.Captures("model_input") {
		var input strings.Builder
		input.WriteString(request.request.SystemPrompt())
		for _, message := range request.request.Messages().All() {
			input.WriteString(message.Text())
		}
		if text, ok := a.session.tracing.Capture(ctx, "model_input", input.String()); ok {
			modelAttributes["content.model_input"] = text
		}
	}
	modelCtx, modelSpan := a.session.tracing.StartSpan(ctx, tracing.Operation{Name: d.parameters.Model.ModelID(), Kind: tracing.KindModel, Attributes: modelAttributes})
	response, err = d.parameters.Model.Generate(modelCtx, request.request)
	modelResultAttributes := map[string]string{}
	if text, ok := a.session.tracing.Capture(ctx, "model_output", response.Message.Text()); ok {
		modelResultAttributes["content.model_output"] = text
	}
	defer func() {
		modelSpan.End(tracing.Result{Outcome: traceOutcome(err), Attributes: modelResultAttributes, Measurements: traceUsage(response.Usage)})
	}()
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

func (a *Session) executeTool(ctx context.Context, d *preparedDefinition, taskID, workID string, call model.ToolCall, implementation tool.Tool, args json.RawMessage) (data tool.Result, err error, canceled bool) {
	ctx, callSpan := a.session.tracing.StartSpan(ctx, tracing.Operation{Name: call.Name(), Kind: tracing.KindTool, Attributes: map[string]string{"tool": call.Name(), "call_id": call.ID(), "work_id": workID}})
	invoked := false
	defer func() {
		attrs := map[string]string{"invoked": fmt.Sprint(invoked)}
		if a.session.tracing.Captures("tool_arguments") {
			if text, ok := a.session.tracing.Capture(ctx, "tool_arguments", string(args)); ok {
				attrs["content.tool_arguments"] = text
			}
		}
		if a.session.tracing.Captures("tool_results") {
			if text, ok := a.session.tracing.Capture(ctx, "tool_results", model.NewToolResult(model.ToolResultInput{Data: data.Data, Content: data.Content}).Envelope()); ok {
				attrs["content.tool_results"] = text
			}
		}
		callSpan.End(tracing.Result{Outcome: traceOutcome(err), Attributes: attrs})
	}()
	arguments := args
	if call.Name() == "run_skill_script" {
		arguments = json.RawMessage(call.Arguments().String())
	}
	if len(d.callbacks.AfterTool) > 0 {
		arguments = slices.Clone(arguments)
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
				after(ToolResultContext{ToolCallContext: callbackContext(), Result: data.Clone(), Invoked: invoked, Err: err})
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
		return tool.Result{}, err, ctx.Err() != nil
	}
	invoked = true
	attrs := map[string]string{"tool": call.Name(), "call_id": call.ID(), "work_id": workID}
	if call.Name() == "run_skill_script" {
		var target struct {
			Skill  string `json:"skill"`
			Script string `json:"script"`
		}
		if json.Unmarshal([]byte(call.Arguments().String()), &target) == nil {
			attrs["skill"] = target.Skill
			attrs["script"] = target.Script
		}
	}
	ctx, span := a.session.tracing.StartSpan(ctx, tracing.Operation{Name: call.Name(), Kind: tracing.KindToolExecution, Attributes: attrs})
	defer func() {
		span.End(tracing.Result{Outcome: traceOutcome(err), Measurements: map[string]float64{"tool.input_bytes": float64(len(args)), "tool.output_bytes": float64(len(data.Data))}})
	}()
	var files *workspace.FS
	if view, ok := ctx.Value(bridgeFileViewKey{}).(bridgeFileView); ok && view.agent == a && view.definition == d {
		files = view.files
	} else {
		files = a.filesForDefinition(d)
	}
	var diskSkills map[string]string
	for _, def := range d.skills {
		if def.Path != "" {
			if diskSkills == nil {
				diskSkills = make(map[string]string)
			}
			diskSkills[def.Name] = skillSourceDirectory(def.Path)
		}
	}
	data, err = executeTool(ctx, implementation, tool.Context{Context: ctx, Agent: a.agentContext(d), CallID: call.ID(), Files: files, DiskSkills: diskSkills, Resources: d.resources.WithWorkspace(files), Work: scopedWork{a}, IDs: a.session.ids,
		AllowTool:   func(name string) bool { return allowsBridgeTool(d, name) },
		ResolveTool: d.tools.Lookup,
		InvokeTool: func(nested context.Context, registry *tool.Registry, nestedCall model.ToolCall) (tool.Result, error) {
			return a.invokeBridgeTool(context.WithValue(nested, bridgeFileViewKey{}, bridgeFileView{a, d, files}), d, taskID, registry, nestedCall)
		}}, args)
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

func traceOutcome(err error) string {
	if err == nil {
		return "success"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	if errors.Is(err, context.Canceled) {
		return "canceled"
	}
	return "error"
}

func traceUsage(u model.Usage) map[string]float64 {
	m := map[string]float64{"model.input_tokens": float64(u.InputTokens), "model.output_tokens": float64(u.OutputTokens), "model.total_tokens": float64(u.TotalTokens)}
	if u.CachedInputTokens != nil {
		m["model.cached_input_tokens"] = float64(*u.CachedInputTokens)
	}
	if u.CacheWriteTokens != nil {
		m["model.cache_write_tokens"] = float64(*u.CacheWriteTokens)
	}
	if u.ReasoningTokens != nil {
		m["model.reasoning_tokens"] = float64(*u.ReasoningTokens)
	}
	return m
}

type bridgeFileViewKey struct{}

type bridgeFileView struct {
	agent      *Session
	definition *preparedDefinition
	files      *workspace.FS
}
