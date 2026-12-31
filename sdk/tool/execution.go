package tool

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/tfukaza/zenloop/sdk/work"
)

// Implementation unwraps SDK metadata, validation, and scheduling decorators.
// The returned implementation remains shared and application-owned. Inspecting
// optional interfaces must not discard the original tool's schema or policy.
func Implementation(t Tool) Tool {
	for {
		switch v := t.(type) {
		case *registeredTool:
			t = v.inner
		case executionTool:
			t = v.inner
		case executionBaseTool:
			t = v.inner
		case reboundTool:
			t = v.implementation
		default:
			return t
		}
	}
}

// Rebind preserves the original frozen schema and execution policy while replacing
// its executable implementation. The result validates output against the original
// schema. Implementations and custom policy captures remain shared and immutable.
func Rebind(original, implementation Tool) (Tool, error) {
	if implementation == nil {
		return nil, fmt.Errorf("tool implementation is required")
	}
	registered, err := register(original)
	if err != nil {
		return nil, err
	}
	required := requiresForeground(BusinessTool(implementation)) || requiresForeground(BusinessTool(registered))
	if required && registered.ExecutionOptions().Mode != ForegroundOnly {
		return nil, fmt.Errorf("tool requires foreground execution")
	}
	policy, base, err := bindingPolicy(registered)
	if err != nil {
		return nil, err
	}
	rebound := *registered
	rebound.inner = reboundTool{implementation: Implementation(implementation), policy: policy, spec: registered.spec, base: base, foreground: required || registered.RequiresForeground()}
	return &rebound, nil
}

type reboundTool struct {
	implementation Tool
	policy         ExecutionConfigured
	spec           Definition
	base           Definition
	foreground     bool
}

func (t reboundTool) Definition() Definition {
	return cloneDefinition(t.spec)
}
func (t reboundTool) Execute(ctx Context, args json.RawMessage) (Result, error) {
	return t.implementation.Execute(ctx, args)
}
func (t reboundTool) ExecutionOptions() ExecutionOptions {
	if t.policy != nil {
		return t.policy.ExecutionOptions()
	}
	return ExecutionOptions{}
}
func (t reboundTool) PrepareArguments(args json.RawMessage) (PreparedCall, error) {
	if t.policy != nil {
		return t.policy.PrepareArguments(args)
	}
	return PreparedCall{Arguments: args}, nil
}
func (t reboundTool) RequiresForeground() bool { return t.foreground }
func (t reboundTool) ExecutionBase() Tool {
	return executionBaseTool{inner: t.implementation, spec: t.base, foreground: t.foreground}
}
func requiresForeground(t Tool) bool {
	required, ok := t.(interface{ RequiresForeground() bool })
	return ok && required.RequiresForeground()
}

// bindingPolicy detaches SDK scheduling state; custom captures remain shared.
func bindingPolicy(t *registeredTool) (ExecutionConfigured, Definition, error) {
	switch inner := t.inner.(type) {
	case executionTool:
		return inner.executionPolicy, inner.base, nil
	case reboundTool:
		return inner.policy, inner.base, nil
	}
	policy, _ := t.inner.(ExecutionConfigured)
	custom, ok := t.inner.(interface{ ExecutionBase() Tool })
	if !ok {
		return policy, t.spec, nil
	}
	base, err := freezeDefinition(custom.ExecutionBase().Definition())
	if err != nil {
		return nil, Definition{}, fmt.Errorf("tool %q execution base: %w", t.spec.Name, err)
	}
	return policy, base, nil
}

// ExecutionMode determines whether a model invocation waits or returns a handle.
type ExecutionMode int

const (
	ForegroundOnly ExecutionMode = iota
	BackgroundOnly
	ModelChoice
)

// ExecutionOptions freezes scheduling policy for a registered tool. Zero timeout
// inherits the invoking agent's ToolTimeout. Session lifetime is the default.
type ExecutionOptions struct {
	Mode     ExecutionMode
	Lifetime work.Lifetime
	Timeout  time.Duration
	// ModelChoosesLifetime exposes a per-call override for background invocations.
	ModelChoosesLifetime bool
}

// ExecutionConfigured supplies optional immutable policy and argument preparation.
type ExecutionConfigured interface {
	ExecutionOptions() ExecutionOptions
	// PrepareArguments returns implementation arguments and effective scheduling options.
	PrepareArguments(json.RawMessage) (PreparedCall, error)
}

// Execution returns a tool's policy; ordinary tools are foreground-only.
func Execution(t Tool) ExecutionOptions {
	if c, ok := t.(ExecutionConfigured); ok {
		return c.ExecutionOptions()
	}
	return ExecutionOptions{}
}

// PrepareArguments removes SDK scheduling fields without changing source bytes.
func PrepareArguments(t Tool, args json.RawMessage) (PreparedCall, error) {
	if c, ok := t.(ExecutionConfigured); ok {
		return c.PrepareArguments(args)
	}
	return PreparedCall{Arguments: args}, nil
}

// PreparedCall contains validated, implementation-facing invocation data.
type PreparedCall struct {
	// DispatchAttributes preserves the outer call in hooks and describes its resolved target in traces.
	DispatchAttributes map[string]string
	Tool               Tool
	Arguments          json.RawMessage
	Background         bool
	Options            ExecutionOptions
}

// Execute invokes a prepared binding and reports whether the implementation
// was called. The caller supplies the execution context and scheduling.
func (p PreparedCall) Execute(ctx Context) (result Result, err error, invoked bool) {
	args := slices.Clone(p.Arguments)
	if binding, ok := p.Tool.(*registeredTool); ok {
		return binding.invoke(ctx, args)
	}
	defer func() {
		if recover() != nil {
			err = fmt.Errorf("tool panic")
		}
		if ctx.Err() != nil {
			err = ctx.Err()
		}
	}()
	if err := ctx.Err(); err != nil {
		return Result{}, err, false
	}
	invoked = true
	result, err = p.Tool.Execute(ctx, args)
	return result, err, invoked
}

type executionTool struct {
	inner      Tool
	foreground bool
	executionPolicy
}

// executionPolicy owns scheduling metadata without retaining an executable target.
type executionPolicy struct {
	nested  bool
	options ExecutionOptions
	spec    Definition
	base    Definition
	input   *jsonschema.Schema
}

// WithExecution wraps a tool without changing its Execute method's arguments.
// ModelChoice supports a direct root object schema; root composition is rejected.
func WithExecution(t Tool, options ExecutionOptions) (Tool, error) {
	if t == nil {
		return nil, fmt.Errorf("tool is required")
	}
	if options.Mode < ForegroundOnly || options.Mode > ModelChoice || !options.Lifetime.Valid() || options.Timeout < 0 {
		return nil, fmt.Errorf("invalid execution options")
	}
	required := requiresForeground(t)
	if wrapped, ok := t.(interface{ ExecutionBase() Tool }); ok {
		required = required || requiresForeground(wrapped.ExecutionBase())
	}
	if required && options.Mode != ForegroundOnly {
		return nil, fmt.Errorf("tool requires foreground execution")
	}
	if usesNestedExecution(t) {
		return WithNestedExecution(t, options)
	}
	if custom, ok := Implementation(t).(interface {
		WithExecution(ExecutionOptions) (Tool, error)
	}); ok {
		return custom.WithExecution(options)
	}
	registered, err := register(BusinessTool(t))
	if err != nil {
		return nil, err
	}
	spec := registered.Definition()
	if options.Mode == ModelChoice || exposesLifetime(options) {
		for _, key := range []string{"$ref", "$dynamicRef", "allOf", "anyOf", "oneOf", "not", "if", "then", "else", "unevaluatedProperties", "propertyNames", "patternProperties", "dependentSchemas", "dependentRequired", "dependencies", "const", "enum", "minProperties", "maxProperties"} {
			if _, ok := spec.Parameters[key]; ok {
				return nil, fmt.Errorf("tool %q: scheduling arguments do not support root %s", spec.Name, key)
			}
		}
	}
	if options.Mode == ModelChoice {
		if err := addSchedulingArgument(&spec, "background", map[string]any{
			"type": "boolean", "description": "Run in the background and return a handle immediately. Omit or use false to wait for the result.",
		}); err != nil {
			return nil, err
		}
	}
	if exposesLifetime(options) {
		if err := addSchedulingArgument(&spec, "lifetime", map[string]any{
			"type": []string{"string", "null"}, "enum": []any{"run", "session", nil}, "description": lifetimeGuidance(options),
		}); err != nil {
			return nil, err
		}
	}
	if options.ModelChoosesLifetime {
		guidance := schedulingGuidance(options)
		spec.Description = appendGuidance(spec.Description, guidance)
		if describe := spec.Callbacks.Describe; describe != nil {
			spec.Callbacks.Describe = func(ctx DescriptionContext) (string, error) {
				description, err := describe(ctx)
				return appendGuidance(description, guidance), err
			}
		}
	}
	return executionTool{inner: registered.inner, foreground: required, executionPolicy: executionPolicy{options: options, spec: spec, base: registered.spec, input: registered.input}}, nil
}

func usesNestedExecution(t Tool) bool {
	switch t := t.(type) {
	case *registeredTool:
		return usesNestedExecution(t.inner)
	case executionTool:
		return t.nested
	case reboundTool:
		policy, ok := t.policy.(executionPolicy)
		return ok && policy.nested
	}
	return false
}

// WithNestedExecution keeps business arguments under an arguments field for
// model-choice calls. Use it for tools whose business schema must stay intact.
func WithNestedExecution(t Tool, options ExecutionOptions) (Tool, error) {
	if t == nil || options.Mode < ForegroundOnly || options.Mode > ModelChoice ||
		!options.Lifetime.Valid() || options.Timeout < 0 || options.ModelChoosesLifetime {
		return nil, fmt.Errorf("invalid nested execution options")
	}
	if usesNestedExecution(t) && Execution(t) == options {
		return t, nil
	}
	base, err := register(BusinessTool(t))
	if err != nil {
		return nil, err
	}
	if base.RequiresForeground() && options.Mode != ForegroundOnly {
		return nil, fmt.Errorf("tool requires foreground execution")
	}
	spec := base.Definition()
	if options.Mode == ModelChoice {
		input := spec.Parameters
		if _, ok := input["$id"]; !ok {
			input["$id"] = "https://zenloop.invalid/nested-tool/" + spec.Name
		}
		spec.Parameters = map[string]any{
			"type": "object", "required": []string{"arguments"}, "additionalProperties": false,
			"properties": map[string]any{"arguments": input, "background": map[string]any{"type": "boolean"}},
		}
	}
	return executionTool{inner: base.inner, foreground: base.RequiresForeground(), executionPolicy: executionPolicy{
		nested: true, options: options, spec: spec, base: base.spec, input: base.input,
	}}, nil
}

func exposesLifetime(options ExecutionOptions) bool {
	return options.ModelChoosesLifetime && options.Mode != ForegroundOnly
}

func addSchedulingArgument(spec *Definition, name string, schema map[string]any) error {
	required, _ := spec.Parameters["required"].([]any)
	for _, field := range required {
		if field == name {
			return fmt.Errorf("tool %q: %s argument is reserved", spec.Name, name)
		}
	}
	props, _ := spec.Parameters["properties"].(map[string]any)
	if props == nil {
		props = map[string]any{}
		spec.Parameters["properties"] = props
	}
	if _, exists := props[name]; exists {
		return fmt.Errorf("tool %q: %s argument is reserved", spec.Name, name)
	}
	props[name] = schema
	return nil
}

func lifetimeGuidance(options ExecutionOptions) string {
	fallback := "session"
	if options.Lifetime == work.RunLifetime {
		fallback = "run"
	}
	return "For background calls, set lifetime to 'run' to stop when the current run ends or 'session' to allow work to continue until the session closes. Omit lifetime or use null. Lifetime defaults to '" + fallback + "'."
}

func schedulingGuidance(options ExecutionOptions) string {
	switch options.Mode {
	case ModelChoice:
		return "Waits for the result by default. Set background to true to return a work handle immediately. " + lifetimeGuidance(options)
	case BackgroundOnly:
		return "Returns a work handle immediately. " + lifetimeGuidance(options)
	default:
		return "Waits for the result before returning."
	}
}

func appendGuidance(description, guidance string) string {
	description = strings.TrimSpace(description)
	if description == "" {
		return guidance
	}
	return description + " " + guidance
}

func (t executionTool) Definition() Definition {
	return cloneDefinition(t.spec)
}
func (t executionTool) Execute(ctx Context, args json.RawMessage) (Result, error) {
	return t.inner.Execute(ctx, args)
}
func (t executionTool) RequiresForeground() bool             { return t.foreground || requiresForeground(t.inner) }
func (t executionPolicy) ExecutionOptions() ExecutionOptions { return t.options }
func (t executionPolicy) PrepareArguments(args json.RawMessage) (PreparedCall, error) {
	call := PreparedCall{Arguments: args, Background: t.options.Mode == BackgroundOnly, Options: t.options}
	if t.nested && t.options.Mode == ModelChoice {
		var envelope struct {
			Arguments  json.RawMessage `json:"arguments"`
			Background bool            `json:"background"`
		}
		if err := DecodeArguments(args, &envelope); err != nil {
			return PreparedCall{}, err
		}
		call.Arguments, call.Background = envelope.Arguments, envelope.Background
	} else if t.options.Mode == ModelChoice || exposesLifetime(t.options) {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(args, &fields); err != nil || fields == nil {
			return PreparedCall{}, fmt.Errorf("arguments must be an object")
		}
		before := len(fields)
		if raw, ok := fields["background"]; ok && t.options.Mode == ModelChoice {
			raw = bytes.TrimSpace(raw)
			if !bytes.Equal(raw, []byte("true")) && !bytes.Equal(raw, []byte("false")) {
				return PreparedCall{}, fmt.Errorf("background must be a boolean")
			}
			call.Background = bytes.Equal(raw, []byte("true"))
			delete(fields, "background")
		}
		if raw, ok := fields["lifetime"]; ok && exposesLifetime(t.options) {
			var lifetime *string
			if err := json.Unmarshal(raw, &lifetime); err != nil {
				return PreparedCall{}, fmt.Errorf("lifetime must be run or session")
			}
			if lifetime != nil {
				if !call.Background {
					return PreparedCall{}, fmt.Errorf("lifetime requires a background call")
				}
				switch *lifetime {
				case "run":
					call.Options.Lifetime = work.RunLifetime
				case "session":
					call.Options.Lifetime = work.SessionLifetime
				default:
					return PreparedCall{}, fmt.Errorf("lifetime must be run or session")
				}
			}
			delete(fields, "lifetime")
		}
		if len(fields) != before {
			var err error
			call.Arguments, err = json.Marshal(fields)
			if err != nil {
				return PreparedCall{}, err
			}
		}
	}
	if err := validateArguments(t.spec.Name, call.Arguments, t.input); err != nil {
		return PreparedCall{}, err
	}
	return call, nil
}

// ExecutionBase returns frozen business metadata and the shared implementation.
func (t executionTool) ExecutionBase() Tool {
	inner := t.inner
	if base, ok := inner.(executionBaseTool); ok {
		inner = base.inner
	}
	return executionBaseTool{inner: inner, spec: t.base, foreground: t.RequiresForeground()}
}

type executionBaseTool struct {
	inner      Tool
	spec       Definition
	foreground bool
}

func (t executionBaseTool) Definition() Definition {
	return cloneDefinition(t.spec)
}
func (t executionBaseTool) Execute(ctx Context, args json.RawMessage) (Result, error) {
	return t.inner.Execute(ctx, args)
}
func (t executionBaseTool) RequiresForeground() bool {
	return t.foreground || requiresForeground(t.inner)
}

// BusinessTool returns the implementation-facing binding without model scheduling fields.
func BusinessTool(t Tool) Tool {
	if wrapped, ok := t.(interface{ ExecutionBase() Tool }); ok {
		base := wrapped.ExecutionBase()
		if requiresForeground(t) && !requiresForeground(base) {
			return executionBaseTool{inner: base, spec: base.Definition(), foreground: true}
		}
		return base
	}
	return t
}
