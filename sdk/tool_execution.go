package sdk

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tfukaza/zenloop/sdk/internal/toolreplay"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tracing"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

type toolExecutor struct {
	agent         *Session
	definition    *preparedDefinition
	registry      *tool.Registry
	limit         int
	timeout       time.Duration
	taskID        string
	emit          func(diagnosticEvent)
	exposed       map[string]bool
	nativeExposed map[string]bool
	requestTools  []model.ToolDefinition
}

func (e toolExecutor) execute(ctx context.Context, calls model.List[model.ToolCall]) ([]model.ToolResult, int) {
	e.exposed = e.agent.deferredExposure(e.definition)
	if model.ToolLoadingCapabilitiesOf(e.definition.parameters.Model).ClientSearch || model.HostedDeferredSearch(e.definition.parameters.Model) {
		clear(e.exposed)
	}
	for name := range e.nativeExposed {
		e.exposed[name] = true
	}
	results := make([]model.ToolResult, calls.Len())
	for i, call := range calls.All() {
		results[i] = model.NewToolResult(model.ToolResultInput{CallID: call.ID(), Name: call.Name(), Error: &model.ToolError{Message: "tool was canceled before execution"}})
	}
	var queuedAt time.Time
	if e.agent.session.tracing != nil {
		queuedAt = time.Now()
	}
	jobs := make(chan int)
	var wg sync.WaitGroup
	var count atomic.Int64
	for range min(e.limit, calls.Len()) {
		wg.Go(func() {
			for i := range jobs {
				if !queuedAt.IsZero() {
					e.agent.session.tracing.Emit(ctx, tracing.Event{Kind: tracing.EventToolQueued, Attributes: map[string]string{"agent_id": e.agent.id, "task_id": e.taskID, "tool": calls.At(i).Name(), "call_id": calls.At(i).ID()}, Measurements: map[string]float64{"tool.queue.duration": time.Since(queuedAt).Seconds()}})
				}
				if ctx.Err() != nil {
					continue
				}
				count.Add(1)
				results[i] = e.invoke(ctx, calls.At(i))
			}
		})
	}
schedule:
	for i := range calls.All() {
		select {
		case <-ctx.Done():
			break schedule
		case jobs <- i:
		}
	}
	close(jobs)
	wg.Wait()
	e.agent.commitDeferred(e.definition)
	return results, int(count.Load())
}

func (e toolExecutor) invoke(ctx context.Context, call model.ToolCall) (result model.ToolResult) {
	output := model.ToolResultInput{CallID: call.ID(), Name: call.Name()}
	defer func() { result = model.NewToolResult(output) }()
	started := time.Now()
	e.emit(diagnosticEvent{Kind: tracing.EventToolStart, CallID: call.ID(), ToolName: call.Name()})
	toolCtx := ctx
	cancel := func() {}
	defer func() { cancel() }()
	var err error
	finishedExecution := false
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("tool panic")
		}
		if !finishedExecution && toolCtx.Err() != nil {
			err = toolCtx.Err()
		}
		if err != nil {
			output.Error = &model.ToolError{Message: err.Error()}
		}
		e.emit(diagnosticEvent{Kind: tracing.EventToolEnd, CallID: call.ID(), ToolName: call.Name(), Duration: time.Since(started), Err: err})
	}()
	if e.definition.deferredNames[call.Name()] && !e.exposed[call.Name()] {
		discovery := loadToolsName
		m := e.definition.parameters.Model
		if model.HostedDeferredSearch(m) {
			discovery = "provider tool search"
		} else if model.ToolLoadingCapabilitiesOf(m).ClientSearch {
			discovery = searchToolsName
		}
		err = fmt.Errorf("tool %q is not loaded; use %s first", call.Name(), discovery)
		return result
	}
	prepared, prepareErr := e.registry.PrepareCall(call)
	if prepareErr != nil {
		e.emit(diagnosticEvent{Kind: tracing.EventToolRejected, Stage: "prepare", CallID: call.ID(), ToolName: call.Name(), Err: prepareErr})
		err = prepareErr
		return result
	}
	if prepared.Background {
		if ctx.Err() != nil {
			err = ctx.Err()
			return result
		}
		r, startErr := e.agent.startTool(e.definition, call, prepared)
		err = startErr
		if err != nil {
			e.emit(diagnosticEvent{Kind: tracing.EventToolRejected, Stage: "admission", CallID: call.ID(), ToolName: call.Name(), Err: err})
		}
		if err == nil {
			snapshot := r.Snapshot()
			output.Work = &snapshot
		}
		return result
	}
	timeout := e.timeout
	if prepared.Options.Timeout > 0 {
		timeout = prepared.Options.Timeout
	}
	executionCtx, executionCancel := context.WithTimeout(ctx, timeout)
	toolCtx, cancel = executionCtx, executionCancel
	var value tool.Result
	value, err, _ = e.agent.executeTool(toolCtx, e.definition, e.taskID, "", call, prepared)
	output.Data, output.Content = value.Data, value.Content
	if err == nil && call.Name() == searchToolsName && model.ToolLoadingCapabilitiesOf(e.definition.parameters.Model).ClientSearch {
		var found struct{ Tools []struct{ Name string } }
		if err = json.Unmarshal(value.Data, &found); err == nil {
			definitions := toolreplay.DefinitionsByName(model.NewList(e.requestTools))
			for _, entry := range found.Tools {
				if definition, known := definitions[entry.Name]; known && definition.Deferred() {
					output.SchemaTools = append(output.SchemaTools, definition.WithDeferred(false))
				}
			}
		}
	}
	finishedExecution = true
	return result
}

func (a *Session) executeTool(ctx context.Context, d *preparedDefinition, taskID, workID string, call model.ToolCall, prepared tool.PreparedCall) (data tool.Result, err error, canceled bool) {
	args := slices.Clone(prepared.Arguments)
	ctx, callSpan := a.session.tracing.StartSpan(ctx, tracing.Operation{Name: call.Name(), Kind: tracing.KindTool, Attributes: map[string]string{"tool": call.Name(), "call_id": call.ID(), "work_id": workID}})
	invoked := false
	defer func() {
		attrs := map[string]string{"invoked": fmt.Sprint(invoked)}
		if a.session.tracing.Captures(tracing.ContentToolArguments) {
			if text, ok := a.session.tracing.Capture(ctx, tracing.ContentToolArguments, string(args)); ok {
				attrs[tracing.ContentAttributePrefix+tracing.ContentToolArguments] = text
			}
		}
		if a.session.tracing.Captures(tracing.ContentToolResults) {
			if text, ok := a.session.tracing.Capture(ctx, tracing.ContentToolResults, model.NewToolResult(model.ToolResultInput{Data: data.Data, Content: data.Content}).Envelope()); ok {
				attrs[tracing.ContentAttributePrefix+tracing.ContentToolResults] = text
			}
		}
		callSpan.End(tracing.Result{Outcome: tracing.Outcome(err), Attributes: attrs})
	}()
	arguments := args
	if prepared.DispatchAttributes != nil {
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
	for name, value := range prepared.DispatchAttributes {
		if _, reserved := attrs[name]; !reserved {
			attrs[name] = value
		}
	}
	ctx, span := a.session.tracing.StartSpan(ctx, tracing.Operation{Name: call.Name(), Kind: tracing.KindToolExecution, Attributes: attrs})
	defer func() {
		span.End(tracing.Result{Outcome: tracing.Outcome(err), Measurements: map[string]float64{"tool.input_bytes": float64(len(args)), "tool.output_bytes": float64(len(data.Data))}})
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
			diskSkills[def.Name] = def.SourceDirectory()
		}
	}
	data, err = executeTool(ctx, prepared.Tool, tool.Context{Context: ctx, Agent: a.agentContext(d), CallID: call.ID(), Files: files, DiskSkills: diskSkills, Resources: d.resources.WithWorkspace(files), Work: scopedWork{a}, IDs: a.session.ids.Tool,
		AllowTool:   func(name string) bool { return allowsBridgeTool(d, name) },
		ResolveTool: d.tools.Lookup,
		InvokeTool: func(nested context.Context, registry *tool.Registry, nestedCall model.ToolCall) (tool.Result, error) {
			return a.invokeBridgeTool(context.WithValue(nested, bridgeFileViewKey{}, bridgeFileView{a, d, files}), d, taskID, registry, nestedCall)
		}}, args)
	return data, err, ctx.Err() != nil
}

func executeTool(ctx context.Context, t tool.Tool, c tool.Context, args json.RawMessage) (text tool.Result, err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("tool panic")
		}
		if ctx.Err() != nil {
			err = ctx.Err()
		}
	}()
	return t.Execute(c, args)
}

type bridgeFileViewKey struct{}

type bridgeFileView struct {
	agent      *Session
	definition *preparedDefinition
	files      *workspace.FS
}

func allowsBridgeTool(d *preparedDefinition, name string) bool {
	if !d.policy.Tools.Permits(name) || !d.ceiling.Tools.Permits(name) {
		return false
	}
	if name == skill.LoadSkillName || name == skill.RunSkillScriptName {
		_, bound := d.tools.Lookup(name)
		return bound
	}
	selected, registered := d.selected.Tools[name]
	return !registered || selected
}

func (a *Session) invokeBridgeTool(ctx context.Context, d *preparedDefinition, taskID string, registry *tool.Registry, call model.ToolCall) (tool.Result, error) {
	if !allowsBridgeTool(d, call.Name()) {
		return tool.Result{}, fmt.Errorf("tool %q is not permitted", call.Name())
	}
	member, ok := registry.Lookup(call.Name())
	if !ok {
		return tool.Result{}, fmt.Errorf("tool %q is not in the bridge catalog", call.Name())
	}
	if bound, ok := d.tools.Lookup(call.Name()); ok && bound != member {
		registry = d.tools
	}
	prepared, err := registry.PrepareCall(call)
	if err != nil {
		return tool.Result{}, err
	}
	if prepared.Background {
		run, err := a.startTool(d, call, prepared)
		if err != nil {
			return tool.Result{}, err
		}
		data, err := json.Marshal(map[string]any{"tool_run_id": run.ID()})
		return tool.Result{Data: data}, err
	}
	timeout := d.parameters.ToolTimeout
	if prepared.Options.Timeout > 0 {
		timeout = prepared.Options.Timeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	data, err, _ := a.executeTool(ctx, d, taskID, "", call, prepared)
	return data, err
}
