package sdk

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/tfukaza/zenloop/sdk/internal/toolreplay"
	"github.com/tfukaza/zenloop/sdk/internal/tools"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tracing"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

// The discovery names must not take the form <Type>Name of a struct in this
// package: zenloop-toolgen would then treat that hand-written tool as generated.

var discoveryToolNames = []string{tools.SearchName, tools.LoadName}

type discoveryTool struct {
	kind  string
	agent *Session
}

func (t discoveryTool) BindAgent(a *Session) tool.Tool { t.agent = a; return t }

func (t discoveryTool) Definition() tool.Definition { return tools.DiscoveryDefinition(t.kind) }

func (t discoveryTool) Execute(c tool.Context, raw json.RawMessage) (tool.Result, error) {
	data, err := t.executeObject(c, raw)
	return tool.Result{Data: data}, err
}

func (t discoveryTool) executeObject(c tool.Context, raw json.RawMessage) (json.RawMessage, error) {
	if err := c.Err(); err != nil {
		return nil, err
	}
	if t.agent == nil {
		return nil, fmt.Errorf("discovery tool requires agent binding")
	}
	a := t.agent
	a.mu.Lock()
	d := a.definition.turnPrepared
	if d == nil {
		d = a.definition.baseline
	}
	a.mu.Unlock()
	if t.kind == tools.LoadName {
		var in struct {
			Names []string `json:"names"`
		}
		if err := tool.DecodeArguments(raw, &in); err != nil {
			return nil, err
		}
		if len(in.Names) == 0 {
			return nil, fmt.Errorf("names must not be empty")
		}
		if model.ToolLoadingCapabilitiesOf(d.parameters.Model).ClientSearch {
			return nil, fmt.Errorf("use %s to load tools on this model", tools.SearchName)
		}
		names := slices.Clone(in.Names)
		sort.Strings(names)
		names = slices.Compact(names)
		for _, n := range names {
			if model.HostedDeferredSearch(d.parameters.Model) && d.deferredNames[n] {
				return nil, fmt.Errorf("use provider tool search for %q", n)
			}
			if _, exists := d.tools.Lookup(n); !exists || !d.selected.Tools[n] {
				return nil, fmt.Errorf("tool %q is unavailable for loading", n)
			}
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		if err := c.Err(); err != nil {
			return nil, err
		}
		for _, n := range names {
			if d.deferredNames[n] && !a.canRetainDeferredLocked(d, n) {
				return nil, fmt.Errorf("tool %q must be enabled in the baseline configuration to retain a load", n)
			}
		}
		if a.definition.pendingLoads == nil {
			a.definition.pendingLoads = map[string]bool{}
		}
		for _, n := range names {
			if d.deferredNames[n] {
				a.definition.pendingLoads[n] = true
			}
		}
		return json.Marshal(map[string]any{"names": names, "available_from": "next_model_request"})
	}
	var in struct {
		Filter    string `json:"filter"`
		Namespace string `json:"namespace"`
		Cursor    string `json:"cursor"`
	}
	if err := tool.DecodeArguments(raw, &in); err != nil {
		return nil, err
	}
	names := []string{}
	for n := range d.deferredNames {
		if d.selected.Tools[n] && !model.HostedDeferredSearch(d.parameters.Model) && (in.Namespace == "" || d.namespaceOf[n].Name == in.Namespace) {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	loaded := a.deferredExposure(d)
	type entry struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		Source      string `json:"source"`
		Namespace   string `json:"namespace,omitempty"`
		Loaded      bool   `json:"loaded"`
	}
	entries := []entry{}
	exact := slices.Contains(names, in.Filter)
	for _, n := range names {
		if err := c.Err(); err != nil {
			return nil, err
		}
		implementation, _ := d.tools.Lookup(n)
		def := implementation.Definition()
		description := def.Description
		if def.Callbacks.Describe != nil {
			var err error
			description, err = def.Callbacks.Describe(tool.DescriptionContext{Context: c.Context, Agent: c.Agent.Clone(), AllowTool: func(name string) bool { return allowsBridgeTool(d, name) }})
			if err != nil {
				return nil, err
			}
		}
		if exact && n != in.Filter {
			continue
		}
		if in.Filter != "" && n != in.Filter && !strings.Contains(strings.ToLower(n+" "+description+" "+d.namespaceOf[n].Name+" "+d.namespaceOf[n].Description), strings.ToLower(in.Filter)) {
			continue
		}
		source := "host"
		if group := d.namespaceOf[n]; d.mcpToolNames[n] && group.Name != "" {
			source = group.Name
		} else if v, ok := tool.Implementation(implementation).(interface{ Source() string }); ok {
			source = v.Source()
		}
		entries = append(entries, entry{n, description, source, d.namespaceOf[n].Name, loaded[n]})
	}
	identityEntries := slices.Clone(entries)
	for i := range identityEntries {
		identityEntries[i].Loaded = false
	}
	identity, _ := json.Marshal(struct {
		Filter    string
		Namespace string
		Names     []entry
	}{in.Filter, in.Namespace, identityEntries})
	sum := sha256.Sum256(identity)
	prefix := fmt.Sprintf("%x", sum[:12])
	offset := 0
	if in.Cursor != "" {
		decoded, err := base64.RawURLEncoding.DecodeString(in.Cursor)
		if err != nil {
			return nil, fmt.Errorf("invalid search cursor")
		}
		parts := strings.Split(string(decoded), ":")
		if len(parts) != 2 || parts[0] != prefix {
			return nil, fmt.Errorf("invalid search cursor")
		}
		offset, err = strconv.Atoi(parts[1])
		if err != nil || offset < 0 || offset >= len(entries) {
			return nil, fmt.Errorf("invalid search cursor")
		}
	}
	end := offset
	for end < len(entries) && end < offset+20 {
		candidate, err := json.Marshal(entries[offset : end+1])
		if err != nil {
			return nil, err
		}
		if len(candidate) > 60<<10 {
			if end == offset {
				return nil, fmt.Errorf("tool metadata exceeds search result size limit")
			}
			break
		}
		end++
	}
	var next *string
	if end < len(entries) {
		cursor := base64.RawURLEncoding.EncodeToString([]byte(prefix + ":" + strconv.Itoa(end)))
		next = &cursor
	}
	return json.Marshal(map[string]any{"tools": entries[offset:end], "next_cursor": next})
}

var _ AgentTool = discoveryTool{}

func sameDeferredAssignment(previous, next *preparedDefinition, name string) bool {
	return previous != nil && previous.deferredNames[name] && next.deferredNames[name] && next.selected.Tools[name]
}

func sameDeferredTool(previous, next *preparedDefinition, name string) bool {
	return sameDeferredAssignment(previous, next, name) &&
		previous.deferredFingerprints[name] == next.deferredFingerprints[name]
}

func (a *Session) reconcileDeferredLocked(d *preparedDefinition) {
	for name := range a.definition.loadedTools {
		if !sameDeferredTool(a.definition.baseline, d, name) {
			delete(a.definition.loadedTools, name)
		}
	}
}

func (a *Session) deferredExposure(d *preparedDefinition) map[string]bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.loadedToolsForLocked(d)
}

func (a *Session) loadedToolsForLocked(d *preparedDefinition) map[string]bool {
	loaded := make(map[string]bool, len(a.definition.loadedTools))
	for name, value := range a.definition.loadedTools {
		if sameDeferredTool(a.definition.baseline, d, name) {
			loaded[name] = value
		}
	}
	return loaded
}

func (a *Session) canRetainDeferredLocked(d *preparedDefinition, name string) bool {
	return a.definition.baseline.selected.Tools[name] && sameDeferredTool(a.definition.baseline, d, name)
}

func (a *Session) commitDeferred(d *preparedDefinition) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.definition.loadedTools == nil {
		a.definition.loadedTools = map[string]bool{}
	}
	for n := range a.definition.pendingLoads {
		if a.canRetainDeferredLocked(d, n) {
			a.definition.loadedTools[n] = true
		}
	}
	a.definition.pendingLoads = nil
}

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
	defer e.agent.beginActivity(AgentActivityCallingTools)()
	e.exposed = e.agent.deferredExposure(e.definition)
	if model.ToolLoadingCapabilitiesOf(e.definition.parameters.Model).ClientSearch || model.HostedDeferredSearch(e.definition.parameters.Model) {
		clear(e.exposed)
	}
	for name := range e.nativeExposed {
		e.exposed[name] = true
	}
	var dequeue func(model.ToolCall)
	if e.agent.runtime.tracing != nil {
		queuedAt := time.Now()
		dequeue = func(call model.ToolCall) {
			e.agent.runtime.tracing.Emit(ctx, tracing.Event{
				Kind: tracing.EventToolQueued,
				Attributes: map[string]string{
					"agent_id": e.agent.id, "task_id": e.taskID, "tool": call.Name(), "call_id": call.ID(),
				},
				Measurements: map[string]float64{"tool.queue.duration": time.Since(queuedAt).Seconds()},
			})
		}
	}
	results, count := tools.ExecuteBatch(ctx, calls, e.limit, dequeue, e.invoke)
	e.agent.commitDeferred(e.definition)
	return results, count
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
		discovery := tools.LoadName
		m := e.definition.parameters.Model
		if model.HostedDeferredSearch(m) {
			discovery = "provider tool search"
		} else if model.ToolLoadingCapabilitiesOf(m).ClientSearch {
			discovery = tools.SearchName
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
	if err == nil && call.Name() == tools.SearchName && model.ToolLoadingCapabilitiesOf(e.definition.parameters.Model).ClientSearch {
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
	defer a.beginActivity(AgentActivityCallingTools)()
	args := prepared.Arguments
	ctx, callSpan := a.runtime.tracing.StartSpan(ctx, tracing.Operation{Name: call.Name(), Kind: tracing.KindTool, Attributes: map[string]string{"tool": call.Name(), "call_id": call.ID(), "work_id": workID}})
	invoked := false
	defer func() {
		attrs := map[string]string{"invoked": fmt.Sprint(invoked)}
		if a.runtime.tracing.Captures(tracing.ContentToolArguments) {
			if text, ok := a.runtime.tracing.Capture(ctx, tracing.ContentToolArguments, string(args)); ok {
				attrs[tracing.ContentAttributePrefix+tracing.ContentToolArguments] = text
			}
		}
		if a.runtime.tracing.Captures(tracing.ContentToolResults) {
			if text, ok := a.runtime.tracing.Capture(ctx, tracing.ContentToolResults, model.NewToolResult(model.ToolResultInput{Data: data.Data, Content: data.Content}).Envelope()); ok {
				attrs[tracing.ContentAttributePrefix+tracing.ContentToolResults] = text
			}
		}
		callSpan.End(tracing.Result{Outcome: tracing.Outcome(err), Attributes: attrs})
	}()
	arguments := args
	if prepared.DispatchAttributes != nil {
		arguments = json.RawMessage(call.Arguments().String())
	}
	callbackContext := func() tool.CallContext {
		return tool.CallContext{
			Context: ctx, Agent: a.agentContext(d),
			CallID: call.ID(), ToolName: call.Name(), WorkID: workID,
			Arguments: slices.Clone(arguments),
		}
	}
	if len(d.callbacks.AfterTool) > 0 {
		defer func() {
			for _, after := range d.callbacks.AfterTool {
				after(tool.CallResultContext{CallContext: callbackContext(), Result: data.Clone(), Invoked: invoked, Err: err})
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
	attrs := map[string]string{"tool": call.Name(), "call_id": call.ID(), "work_id": workID}
	for name, value := range prepared.DispatchAttributes {
		if _, reserved := attrs[name]; !reserved {
			attrs[name] = value
		}
	}
	ctx, span := a.runtime.tracing.StartSpan(ctx, tracing.Operation{Name: call.Name(), Kind: tracing.KindToolExecution, Attributes: attrs})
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
	data, err, invoked = prepared.Execute(tool.Context{Context: ctx, Agent: a.agentContext(d), CallID: call.ID(), WorkID: workID, Files: files, DiskSkills: diskSkills, Resources: d.resources.WithWorkspace(files), Work: scopedWork{a}, IDs: a.runtime.ids.Tool,
		AllowTool:   func(name string) bool { return allowsBridgeTool(d, name) },
		ResolveTool: d.tools.Lookup,
		InvokeTool: func(nested context.Context, registry *tool.Registry, nestedCall model.ToolCall) (tool.Result, error) {
			return a.invokeBridgeTool(context.WithValue(nested, bridgeFileViewKey{}, bridgeFileView{a, d, files}), d, taskID, registry, nestedCall)
		}})
	return data, err, ctx.Err() != nil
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
