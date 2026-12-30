package sdk

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/tfukaza/zenloop/sdk/internal/toolreplay"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tracing"
)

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
			Result:      result.clone(), Status: terminalStatus(err, canceled), Err: err,
		})
	}
	if a.session.tracing != nil {
		a.emitWorkEvent(ctx, task.id, diagnosticEvent{
			Kind: tracing.EventTaskEnd, Duration: time.Since(started), Usage: result.Usage.Clone(),
			ModelCalls: result.ModelCalls, ToolCalls: result.ToolCalls, Err: err,
		})
	}
	return result, err, canceled
}

func (a *Session) execute(ctx context.Context, task *Task) (result TaskResult, taskErr error) {
	definition := a.configuration()

	emit := func(e diagnosticEvent) { a.emitWorkEvent(ctx, task.id, e) }
	var turnPending bool
	var turnEvent diagnosticEvent
	var turnStarted time.Time
	endTurn := func(err error) {
		if !turnPending {
			return
		}
		turnPending = false
		turnEvent.Duration = time.Since(turnStarted)
		turnEvent.Err = err
		if turnEvent.Err == nil {
			turnEvent.Err = ctx.Err()
		}
		a.emitWorkEvent(ctx, task.id, turnEvent)
	}
	defer func() { endTurn(taskErr) }()
	a.mu.Lock()
	continuation := a.continuation
	a.continuation = false
	a.mu.Unlock()
	applied, err := a.taskBoundary(ctx, task, true, TaskStartDelivery)
	if err != nil {
		return result, err
	}
	if !applied && !continuation {
		return result, nil
	}
	if err := a.closeInterruptedContinuations(task.id); err != nil {
		return result, err
	}
	var continuationText *string
	var toolBoundary bool
	for {
		if toolBoundary {
			if _, err := a.taskBoundary(ctx, task, false, UrgentBoundaryDelivery); err != nil {
				return result, err
			}
			toolBoundary = false
		}
		next, err := a.configureTurn(ctx, task, result.ModelCalls+1)
		if err != nil {
			return result, err
		}
		preparedDefinition, prepareErr := a.turnDefinition(next)
		if prepareErr != nil {
			return result, prepareErr
		}
		definition = preparedDefinition
		task.deleteOnEnd = definition.parameters.DeleteOnTaskEnd
		cfg := definition.parameters
		if result.ModelCalls >= cfg.MaxModelCalls {
			return result, ErrModelCallLimit
		}
		if err := ctx.Err(); err != nil {
			return result, err
		}
		preparation, err := a.prepareContext(ctx, task, result.ModelCalls+1, definition)
		if err != nil {
			return result, err
		}
		if err := a.refreshRuntimeContext(ctx, definition, nil); err != nil {
			return result, err
		}
		if continuationText != nil {
			if err := a.appendRuntimeContinuation(task.id, result.ModelCalls+1, *continuationText); err != nil {
				return result, err
			}
			continuationText = nil
		}
		base, tools, err := a.composeSystemPrompt(ctx, task, result.ModelCalls+1, a.requestHistory(), definition)
		if err != nil {
			return result, err
		}
		template := model.RequestInput{SystemPrompt: base, Tools: tools, ProviderMCP: definition.providerMCP, ToolNamespaces: definition.discoveryNamespaces(), RequestOnlyMessages: a.systemNotices(task.id, preparation.SystemNotices)}
		type requestCandidate struct {
			input    model.Request
			prepared *model.PreparedRequest
		}
		var candidates []requestCandidate
		var candidatesMu sync.Mutex
		reuseCandidates := definition.callbacks.ManageContext != nil
		prepare := func(window ContextWindow) (*model.PreparedRequest, error) {
			request := projectContextWindow(cfg.Model, template, window)
			if !reuseCandidates {
				return model.PrepareRequest(ctx, cfg.Model, request, cfg.Images)
			}
			candidatesMu.Lock()
			defer candidatesMu.Unlock()
			for _, candidate := range candidates {
				if candidate.input.Equal(request) {
					return candidate.prepared, nil
				}
			}
			prepared, err := model.PrepareRequest(ctx, cfg.Model, request, cfg.Images)
			if err == nil {
				candidates = append(candidates, requestCandidate{input: request, prepared: prepared})
			}
			return prepared, err
		}
		prepared, err := prepare(a.ContextWindow())
		if err != nil {
			return result, err
		}
		prepared, err = a.manageContext(ctx, task, result.ModelCalls+1, definition, prepared, base, prepare, tools, &result.Usage)
		if err != nil {
			return result, err
		}
		requestCtx, cancel := context.WithTimeout(ctx, cfg.ModelTimeout)
		callStarted := time.Now()
		response, err, invoked := a.generate(requestCtx, definition, task.id, result.ModelCalls+1, prepared, func() {
			result.ModelCalls++
			emit(diagnosticEvent{Kind: tracing.EventModelStart, ModelCall: result.ModelCalls})
		})
		prepared.RecordTokenCount(response.InputTokenCount)
		cancel()
		if !invoked {
			return result, err
		}
		var state *toolreplay.State
		var nativeExposed map[string]bool
		if caps := model.ToolLoadingCapabilitiesOf(cfg.Model); model.HostedDeferredSearch(cfg.Model) || caps.InlineUpdates || caps.ClientSearch {
			identity := model.IdentityOf(cfg.Model)
			var timeline toolreplay.Timeline
			for i, entry := range a.ContextWindow().All() {
				timeline.Add(entry.toolState, identity, i)
			}
			state, nativeExposed = timeline.AfterResponse(identity, tools, prepared, response.LoadedTools)
		}
		responseMessage := ContextMessage{Message: response.Message, toolState: state}
		if a.session.tracing != nil {
			turnPending = true
			turnStarted = callStarted
			turnEvent = diagnosticEvent{Kind: tracing.EventTurnEnd, ModelCall: result.ModelCalls, Usage: response.Usage}
		}
		result.Usage.Add(response.Usage)
		result.StopReason = response.StopReason
		emit(diagnosticEvent{Kind: tracing.EventModelEnd, InputTokenCount: prepared.CachedTokenCount(), ModelCall: result.ModelCalls,
			Duration: time.Since(callStarted), Usage: response.Usage, Err: err})
		if logErr := a.logTokenCount(result.ModelCalls, prepared.CachedTokenCount()); logErr != nil {
			return result, logErr
		}
		if err != nil {
			var identityErr *identityAllocationError
			if errors.Is(err, ErrInvalidResponse) || errors.As(err, &identityErr) {
				return result, err
			}
			if response.Message.Role() == model.Assistant && !response.Message.Replay().Empty() {
				if appendErr := a.commitTransition(responseMessage, nil); appendErr != nil {
					return result, appendErr
				}
			}
			return result, &ProviderError{err}
		}
		if appendErr := a.commitTransition(responseMessage, nil); appendErr != nil {
			return result, appendErr
		}
		a.mu.Lock()
		a.observation = &ModelObservation{Model: cfg.Model, Request: prepared, OutputTokens: response.Usage.OutputTokens}
		a.mu.Unlock()
		switch response.StopReason {
		case model.Continue:
			endTurn(nil)
			continue
		case model.OutputLimit:
			return result, ErrOutputLimit
		case model.Refusal:
			return result, ErrRefusal
		case model.Blocked:
			return result, ErrBlocked
		case model.Complete:
			if definition.outputSchema != nil {
				endTurn(nil)
				work, err := a.taskBoundary(ctx, task, true, CompletionDelivery)
				if err != nil {
					return result, err
				}
				if !work {
					continuationText = new("Return the final result by calling " + resultSubmissionToolDefinitionName + " alone with an object matching its schema.")
				}
				continue
			}
			candidate := result
			candidate.Text = response.Message.Text()
			endTurn(nil)
			done, feedback, err := a.tryEndTask(ctx, task, definition, candidate)
			if err != nil {
				return result, err
			}
			if done {
				result.Text = candidate.Text
				return result, nil
			}
			continuationText = feedback
		case model.ToolCalls:
			calls := response.Message.ToolCalls()
			if definition.outputSchema != nil && hasSubmission(calls) {
				candidate, err := a.submitResult(ctx, calls, definition, task.id, &result, emit)
				if err != nil {
					return result, err
				}
				endTurn(nil)
				if candidate != nil {
					done, feedback, err := a.tryEndTask(ctx, task, definition, *candidate)
					if err != nil {
						return result, err
					}
					if done {
						return *candidate, nil
					}
					continuationText = feedback
				}
				toolBoundary = true
				continue
			}
			// No tool side effects when there is no budget to consume their results.
			if result.ModelCalls == cfg.MaxModelCalls {
				return result, ErrModelCallLimit
			}
			executor := toolExecutor{agent: a, definition: definition, registry: definition.tools, limit: cfg.MaxConcurrentTools, timeout: cfg.ToolTimeout, taskID: task.id, emit: emit, nativeExposed: nativeExposed, requestTools: tools}
			results, count := executor.execute(ctx, calls)
			result.ToolCalls += count
			if err := a.appendMessage(model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: results})); err != nil {
				return result, err
			}
			if err := ctx.Err(); err != nil {
				return result, err
			}
			toolBoundary = true
		default:
			return result, fmt.Errorf("%w: unknown stop reason %q", ErrInvalidResponse, response.StopReason)
		}
		endTurn(nil)
	}
}

func (a *Session) configureTurn(ctx context.Context, run *Task, call int) (*preparedDefinition, error) {
	base := a.configuration()
	if base.callbacks.Configure == nil {
		return base, ctx.Err()
	}
	patch, err := base.callbacks.Configure(ConfigurationContext{Context: ctx, Agent: a.agentContext(base), Definition: *base.definition(), TaskID: run.id, ModelCall: call})
	if err != nil {
		return nil, fmt.Errorf("configure callback: %w", err)
	}
	c := patch.Callbacks
	if c.Configure != nil || c.BeforeTask != nil || c.AfterTask != nil || c.BeforeDelivery != nil || c.AfterDelivery != nil || c.ShouldDeliver != nil || c.ShouldWake != nil || c.FormatDelivery != nil {
		return nil, fmt.Errorf("configure callback: task, delivery, and Configure callbacks require Session.Update")
	}
	patch, err = snapshotUpdate(ctx, patch, base.parameters)
	if err != nil {
		return nil, fmt.Errorf("configure callback: %w", err)
	}
	next, err := a.prepareUpdateWithResources(ctx, base, patch, false, false)
	if err != nil {
		return nil, fmt.Errorf("configure callback: %w", err)
	}
	return next, nil
}

func (a *Session) prepareContext(ctx context.Context, run *Task, call int, definition *preparedDefinition) (ContextPreparation, error) {
	var out ContextPreparation
	if definition.callbacks.PrepareContext != nil {
		editor, expire := a.editor(ctx)
		var err error
		out, err = func() (ContextPreparation, error) {
			defer expire()
			return definition.callbacks.PrepareContext(ModelCallContext{Context: ctx, Agent: a.agentContext(definition), TaskID: run.id, ModelCall: call, Editor: editor})
		}()
		if err != nil {
			return out, fmt.Errorf("prepare context callback: %w", err)
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return out, a.history.validate()
}

func (a *Session) manageContext(ctx context.Context, task *Task, call int, d *preparedDefinition, request *model.PreparedRequest, base string, prepare func(ContextWindow) (*model.PreparedRequest, error), tools []model.ToolDefinition, usage *model.Usage) (*model.PreparedRequest, error) {
	if d.callbacks.ManageContext == nil {
		return request, nil
	}
	editor, expire := a.editor(ctx)
	defer expire()
	var mu sync.Mutex
	active := true
	var extra model.Usage
	record := func(u model.Usage) error {
		mu.Lock()
		defer mu.Unlock()
		if !active {
			return ErrEditorExpired
		}
		extra.Add(u)
		return nil
	}
	defer func() { mu.Lock(); active = false; usage.Add(extra); mu.Unlock() }()
	a.mu.Lock()
	var previous *ModelObservation
	if a.observation != nil {
		copy := *a.observation
		previous = &copy
	}
	a.mu.Unlock()
	notices := request.Request().RequestOnlyMessages()
	var currentToolExposure func(ToolExposure) bool
	caps := model.ToolLoadingCapabilitiesOf(d.parameters.Model)
	if caps.ClientSearch || caps.RetainToolExposures {
		current := toolreplay.DefinitionsByName(model.NewList(tools))
		identity := model.IdentityOf(d.parameters.Model)
		currentToolExposure = func(exposure ToolExposure) bool {
			if !exposure.matches(identity) {
				return false
			}
			now := current[exposure.Definition.Name()]
			return now.Deferred() && now.ExposureVersion() == exposure.Definition.ExposureVersion()
		}
	}
	c := ContextManagementContext{Context: ctx, Agent: a.agentContext(d), TaskID: task.id, ModelCall: call, Request: request, Window: a.ContextWindow(), RequestOnlyMessages: notices, Previous: previous, recordUsage: record, Editor: editor, baseSystemPrompt: base,
		currentToolExposure: currentToolExposure,
		prepareWindow: func(window ContextWindow) (*model.PreparedRequest, error) {
			if err := editor.apply(func() error { return nil }); err != nil {
				return nil, err
			}
			return prepare(window)
		}}
	if err := d.callbacks.ManageContext(c); err != nil {
		return nil, fmt.Errorf("manage context callback: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var changed bool
	if err := editor.apply(func() error { changed = editor.changed; return nil }); err != nil {
		return nil, err
	}
	if !changed {
		return request, nil
	}
	a.mu.Lock()
	err := a.history.validate()
	a.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return prepare(a.ContextWindow())
}

func (a *Session) generate(ctx context.Context, d *preparedDefinition, taskID string, call int, request *model.PreparedRequest, start func()) (response model.Response, err error, invoked bool) {
	if len(d.callbacks.AfterModel) > 0 {
		defer func() {
			for _, after := range d.callbacks.AfterModel {
				snapshot := response
				snapshot.Message = response.Message
				snapshot.Usage = response.Usage.Clone()
				snapshot.Metadata = response.Metadata.Clone()
				snapshot.LoadedTools = slices.Clone(response.LoadedTools)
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
	if a.session.tracing.Captures(tracing.ContentModelInput) {
		var input strings.Builder
		input.WriteString(request.Request().SystemPrompt())
		for _, message := range request.Request().Messages().All() {
			input.WriteString(message.Text())
		}
		if text, ok := a.session.tracing.Capture(ctx, tracing.ContentModelInput, input.String()); ok {
			modelAttributes[tracing.ContentAttributePrefix+tracing.ContentModelInput] = text
		}
	}
	modelCtx, modelSpan := a.session.tracing.StartSpan(ctx, tracing.Operation{Name: d.parameters.Model.ModelID(), Kind: tracing.KindModel, Attributes: modelAttributes})
	response, err = d.parameters.Model.Generate(modelCtx, request.Request())
	modelResultAttributes := map[string]string{}
	if text, ok := a.session.tracing.Capture(ctx, tracing.ContentModelOutput, response.Message.Text()); ok {
		modelResultAttributes[tracing.ContentAttributePrefix+tracing.ContentModelOutput] = text
	}
	defer func() {
		modelSpan.End(tracing.Result{Outcome: tracing.Outcome(err), Attributes: modelResultAttributes, Measurements: traceUsage(response.Usage)})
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
			id, allocationErr := a.session.ids.Tool.Next(ctx, calls[i].Name())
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

// validateResponse rejects malformed primary output before observers or history see it.
func validateResponse(response model.Response) error {
	if response.Message.Role() != model.Assistant || response.Message.ToolResults().Len() != 0 {
		return fmt.Errorf("%w: expected assistant output without tool results", ErrInvalidResponse)
	}
	switch response.StopReason {
	case model.Complete, model.Continue:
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

func validateCalls(calls model.List[model.ToolCall]) error {
	if calls.Len() == 0 {
		return fmt.Errorf("%w: empty tool batch", ErrInvalidResponse)
	}
	seen := make(map[string]bool, calls.Len())
	for _, c := range calls.All() {
		if c.ID() == "" || c.Name() == "" || seen[c.ID()] {
			return fmt.Errorf("%w: missing or duplicate tool-call ID/name", ErrInvalidResponse)
		}
		seen[c.ID()] = true
	}
	return nil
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

// identityAllocationError distinguishes local admission failure from provider failure.
type identityAllocationError struct{ err error }

func (e *identityAllocationError) Error() string { return e.err.Error() }

func (e *identityAllocationError) Unwrap() error { return e.err }
