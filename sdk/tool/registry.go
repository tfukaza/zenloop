package tool

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/tfukaza/zenloop/sdk/internal/jsonsnapshot"
	"github.com/tfukaza/zenloop/sdk/internal/toolschema"
	"github.com/tfukaza/zenloop/sdk/model"
)

var validName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]{0,63}$`)

// Registry snapshots definitions and provides an immutable tool lookup.
type Registry struct {
	byName  map[string]*registeredTool
	ordered []*registeredTool
}

func NewRegistry(tools []Tool) (*Registry, error) {
	r := &Registry{byName: make(map[string]*registeredTool, len(tools)), ordered: make([]*registeredTool, 0, len(tools))}
	for _, t := range tools {
		registered, err := register(t)
		if err != nil {
			return nil, err
		}
		name := registered.spec.Name
		if _, exists := r.byName[name]; exists {
			return nil, fmt.Errorf("duplicate tool %q", name)
		}
		r.byName[name] = registered
		r.ordered = append(r.ordered, registered)
	}
	return r, nil
}

func (r *Registry) Lookup(name string) (Tool, bool) {
	t := r.byName[name]
	if t == nil {
		return nil, false
	}
	return t, true
}

// Names returns registered tool names in registration order.
func (r *Registry) Names() []string {
	names := make([]string, len(r.ordered))
	for i, t := range r.ordered {
		names[i] = t.spec.Name
	}
	return names
}

// HasDynamicDescriptions reports whether resolving descriptions invokes callbacks.
func (r *Registry) HasDynamicDescriptions() bool {
	for _, t := range r.ordered {
		if t.spec.Callbacks.Describe != nil {
			return true
		}
	}
	return false
}

// Definitions snapshots tool schemas in registration order without invoking description callbacks.
func (r *Registry) Definitions() []Definition {
	if len(r.ordered) == 0 {
		return nil
	}
	defs := make([]Definition, len(r.ordered))
	for i, t := range r.ordered {
		defs[i] = t.Definition()
	}
	return defs
}

// freezeDefinition snapshots caller-owned schemas and callback lists.
func freezeDefinition(d Definition) (Definition, error) {
	if err := d.Callbacks.validate(); err != nil {
		return Definition{}, err
	}
	var frozen Definition
	if err := jsonsnapshot.Freeze(d, &frozen); err != nil {
		return Definition{}, err
	}
	frozen.Callbacks = d.Callbacks.clone()
	return frozen, nil
}

func cloneDefinition(d Definition) Definition {
	d.Parameters = jsonsnapshot.Object(d.Parameters)
	d.OutputSchema = jsonsnapshot.Object(d.OutputSchema)
	d.Callbacks = d.Callbacks.clone()
	return d
}

// ResolveDefinitions renders independently owned wire definitions in registration
// order. Each callback receives its own agent snapshot. Registration never invokes
// callbacks, and resolution does not change registry schemas or descriptions.
func (r *Registry) ResolveDefinitions(ctx DescriptionContext) ([]model.ToolDefinition, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	resolved := make([]model.ToolDefinition, 0, len(r.ordered))
	for _, t := range r.ordered {
		d := t.spec
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		description, err := resolveDescription(ctx, d)
		if errors.Is(err, ErrToolHidden) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		definition, err := model.NewToolDefinition(model.ToolDefinitionInput{Name: d.Name, Description: description, Parameters: d.Parameters, OutputSchema: d.OutputSchema})
		if err != nil {
			return nil, err
		}
		resolved = append(resolved, definition)
	}
	if len(resolved) == 0 {
		return nil, nil
	}
	return resolved, nil
}

// ResolveDescription resolves a tool description with a fresh agent snapshot.
func ResolveDescription(ctx DescriptionContext, t Tool) (string, error) {
	return resolveDescription(ctx, t.Definition())
}

func resolveDescription(ctx DescriptionContext, d Definition) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if d.Callbacks.Describe == nil {
		return d.Description, nil
	}
	ctx.Agent = ctx.Agent.Clone()
	text, err := d.Callbacks.Describe(ctx)
	if err != nil {
		return "", fmt.Errorf("tool %q description callback: %w", d.Name, err)
	}
	return text, ctx.Err()
}

// register freezes one tool binding. Existing bindings are immutable and reusable.
func register(t Tool) (*registeredTool, error) {
	if t == nil {
		return nil, fmt.Errorf("nil tool")
	}
	if registered, ok := t.(*registeredTool); ok {
		return registered, nil
	}
	d := t.Definition()
	if !validName.MatchString(d.Name) {
		return nil, fmt.Errorf("invalid tool name %q", d.Name)
	}
	if d.Parameters["type"] != "object" {
		return nil, fmt.Errorf("tool %q parameters must be an object schema", d.Name)
	}
	if d.Name == model.ToolSearchName {
		d.OutputSchema = map[string]any{
			"type": "object",
			"properties": map[string]any{"tools": map[string]any{
				"type": "array", "maxItems": MaxSearchMatches, "uniqueItems": true,
				"items": map[string]any{"type": "string", "minLength": 1},
			}},
			"required":             []string{"tools"},
			"additionalProperties": false,
		}
	}
	if d.OutputSchema["type"] != "object" {
		return nil, fmt.Errorf("tool %q output schema must be an object schema", d.Name)
	}
	frozen, err := freezeDefinition(d)
	if err != nil {
		return nil, fmt.Errorf("tool %q schema: %w", d.Name, err)
	}
	input, err := toolschema.Compile(frozen.Name, frozen.Parameters)
	if err != nil {
		return nil, fmt.Errorf("tool %q schema: %w", d.Name, err)
	}
	output, err := toolschema.Compile(frozen.Name+"-output", frozen.OutputSchema)
	if err != nil {
		return nil, fmt.Errorf("tool %q output schema: %w", d.Name, err)
	}
	return &registeredTool{inner: t, spec: frozen, input: input, schema: output}, nil
}

// ValidateCall checks the registered tool name and validates the original JSON
// argument object against its frozen schema. It does not modify or coerce data.
// It is safe for concurrent calls after successful registry construction.
func (r *Registry) ValidateCall(call model.ToolCall) error {
	t, ok := r.byName[call.Name()]
	if !ok {
		return argumentError(call.Name(), "/", "unknown tool")
	}
	return validateArguments(call.Name(), json.RawMessage(call.Arguments().String()), t.input)
}

// PrepareCall validates both the advertised and implementation-facing arguments.
func (r *Registry) PrepareCall(call model.ToolCall) (PreparedCall, error) {
	if err := r.ValidateCall(call); err != nil {
		return PreparedCall{}, err
	}
	t, _ := r.Lookup(call.Name())
	if resolver, ok := Implementation(t).(interface {
		PrepareInvocation(json.RawMessage) (PreparedCall, error)
	}); ok {
		return resolver.PrepareInvocation(json.RawMessage(call.Arguments().String()))
	}
	prepared, err := PrepareArguments(t, json.RawMessage(call.Arguments().String()))
	if err != nil {
		return PreparedCall{}, err
	}
	prepared.Tool = t
	return prepared, nil
}

// PrepareBackground validates host-supplied business arguments and schedules the
// original binding with its configured default lifetime and timeout.
func (r *Registry) PrepareBackground(name string, args json.RawMessage) (PreparedCall, error) {
	t, ok := r.byName[name]
	if !ok {
		return PreparedCall{}, fmt.Errorf("unknown tool %q", name)
	}
	options := t.ExecutionOptions()
	if t.RequiresForeground() || options.Mode == ForegroundOnly {
		return PreparedCall{}, fmt.Errorf("tool %q is foreground-only", name)
	}
	base, err := register(BusinessTool(t))
	if err != nil {
		return PreparedCall{}, err
	}
	if base.RequiresForeground() {
		return PreparedCall{}, fmt.Errorf("tool %q is foreground-only", name)
	}
	if err := validateArguments(name, args, base.input); err != nil {
		return PreparedCall{}, err
	}
	return PreparedCall{Tool: t, Arguments: slices.Clone(args), Background: true, Options: options}, nil
}

// Invoke validates a foreground invocation and its result. Arguments and results
// are independently owned; tools must not mutate result bytes after returning.
func (r *Registry) Invoke(ctx Context, call model.ToolCall) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	p, err := r.PrepareCall(call)
	if err != nil {
		return Result{}, err
	}
	if ctx.CallID == "" {
		ctx.CallID = call.ID()
	}
	return ExecuteForeground(ctx, p)
}

// ExecuteForeground runs a prepared call where background execution is unavailable.
func ExecuteForeground(ctx Context, p PreparedCall) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if p.Background {
		return Result{}, fmt.Errorf("background execution is unavailable")
	}
	if p.Options.Timeout > 0 {
		timed, cancel := context.WithTimeout(ctx.Context, p.Options.Timeout)
		defer cancel()
		ctx.Context = timed
	}
	result, err, _ := p.Execute(ctx)
	return result, err
}

// registeredTool owns one immutable registered binding and its validation schemas.
type registeredTool struct {
	inner  Tool
	spec   Definition
	input  *jsonschema.Schema
	schema *jsonschema.Schema
}

func (t *registeredTool) Definition() Definition {
	return cloneDefinition(t.spec)
}
func (t *registeredTool) ExecutionOptions() ExecutionOptions { return Execution(t.inner) }
func (t *registeredTool) PrepareArguments(args json.RawMessage) (PreparedCall, error) {
	return PrepareArguments(t.inner, args)
}
func (t *registeredTool) RequiresForeground() bool {
	return requiresForeground(t.inner)
}
func (t *registeredTool) Execute(ctx Context, args json.RawMessage) (result Result, err error) {
	result, err, _ = t.invoke(ctx, args)
	return result, err
}

func (t *registeredTool) invoke(ctx Context, args json.RawMessage) (result Result, err error, invoked bool) {
	callbacks := t.spec.Callbacks
	arguments := args
	if len(callbacks.AfterCall) != 0 {
		arguments = slices.Clone(args)
		defer func() {
			for _, after := range callbacks.AfterCall {
				after(CallResultContext{
					CallContext: t.callContext(ctx, arguments), Result: result.Clone(),
					Invoked: invoked, Err: err,
				})
			}
		}()
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err, false
	}
	for _, before := range callbacks.BeforeCall {
		err := before(t.callContext(ctx, arguments))
		if ctx.Err() != nil {
			return Result{}, ctx.Err(), false
		}
		if err != nil {
			return Result{}, fmt.Errorf("before tool call callback: %w", err), false
		}
	}
	result, err = t.execute(ctx, args)
	return result, err, true
}

func (t *registeredTool) callContext(ctx Context, args json.RawMessage) CallContext {
	return CallContext{
		Context: ctx.Context, Agent: ctx.Agent.Clone(),
		CallID: ctx.CallID, ToolName: t.spec.Name, WorkID: ctx.WorkID,
		Arguments: slices.Clone(args),
	}
}

func (t *registeredTool) execute(ctx Context, args json.RawMessage) (result Result, err error) {
	defer func() {
		if recover() != nil {
			result = Result{}
			err = fmt.Errorf("tool panic")
		}
		if ctx.Err() != nil {
			err = ctx.Err()
		}
	}()
	result, err = t.inner.Execute(ctx, args)
	for i, part := range result.Content {
		if !part.Image.Empty() && part.Text != "" {
			result.Content[i] = model.ContentPart{Text: "[Invalid tool content omitted]"}
			err = errors.Join(err, fmt.Errorf("tool %q returned a content part containing text and image", t.spec.Name))
		}
	}

	if len(result.Data) == 0 && err != nil {
		return result.Clone(), err
	}
	decoder := json.NewDecoder(bytes.NewReader(result.Data))
	decoder.UseNumber()
	var object map[string]any
	if decodeErr := decoder.Decode(&object); decodeErr != nil || object == nil {
		return Result{}, fmt.Errorf("tool %q returned invalid object data", t.spec.Name)
	}
	if decoder.Decode(new(any)) != io.EOF {
		return Result{}, fmt.Errorf("tool %q returned multiple JSON values", t.spec.Name)
	}
	if t.schema.Validate(object) != nil {
		return Result{}, fmt.Errorf("tool %q result does not match output schema", t.spec.Name)
	}
	return result.Clone(), err
}

func (t *registeredTool) ExecutionBase() Tool {
	if _, ok := t.inner.(interface{ ExecutionBase() Tool }); ok {
		return BusinessTool(t.inner)
	}
	return executionBaseTool{inner: t.inner, spec: t.spec}
}
