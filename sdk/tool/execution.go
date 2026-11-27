package tool

import (
	"bytes"
	"encoding/json"
	"fmt"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/work"
)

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
}

// ExecutionConfigured supplies optional immutable policy and argument preparation.
type ExecutionConfigured interface {
	ExecutionOptions() ExecutionOptions
	PrepareArguments(json.RawMessage) (json.RawMessage, bool, error)
}

// Execution returns a tool's policy; ordinary tools are foreground-only.
func Execution(t Tool) ExecutionOptions {
	if c, ok := t.(ExecutionConfigured); ok {
		return c.ExecutionOptions()
	}
	return ExecutionOptions{}
}

// PrepareArguments removes SDK scheduling fields without changing source bytes.
func PrepareArguments(t Tool, args json.RawMessage) (json.RawMessage, bool, error) {
	if c, ok := t.(ExecutionConfigured); ok {
		return c.PrepareArguments(args)
	}
	return args, false, nil
}

// PreparedCall contains validated, implementation-facing invocation data.
type PreparedCall struct {
	Tool       Tool
	Arguments  json.RawMessage
	Background bool
	Options    ExecutionOptions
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
	args, bg, err := PrepareArguments(t, json.RawMessage(call.Arguments().String()))
	if err != nil {
		return PreparedCall{}, err
	}
	return PreparedCall{Tool: t, Arguments: args, Background: bg, Options: Execution(t)}, nil
}

type executionTool struct {
	inner      Tool
	foreground bool
	executionPolicy
}

// executionPolicy owns scheduling metadata without retaining an executable target.
type executionPolicy struct {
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
	if options.Mode < ForegroundOnly || options.Mode > ModelChoice || options.Lifetime < work.SessionLifetime || options.Lifetime > work.TaskLifetime || options.Timeout < 0 {
		return nil, fmt.Errorf("invalid execution options")
	}
	if custom, ok := Implementation(t).(interface {
		WithExecution(ExecutionOptions) (Tool, error)
	}); ok {
		return custom.WithExecution(options)
	}
	required := requiresForeground(t)
	if wrapped, ok := t.(interface{ ExecutionBase() Tool }); ok {
		t = wrapped.ExecutionBase()
	}
	required = required || requiresForeground(t)
	if required && options.Mode != ForegroundOnly {
		return nil, fmt.Errorf("tool requires foreground execution")
	}
	registered, err := register(t)
	if err != nil {
		return nil, err
	}
	spec := registered.Definition()
	if options.Mode == ModelChoice {
		for _, key := range []string{"$ref", "$dynamicRef", "allOf", "anyOf", "oneOf", "not", "if", "then", "else", "unevaluatedProperties", "propertyNames", "patternProperties", "dependentSchemas", "dependentRequired", "dependencies", "const", "enum", "minProperties", "maxProperties"} {
			if _, ok := spec.Parameters[key]; ok {
				return nil, fmt.Errorf("tool %q: model-choice execution does not support root %s", spec.Name, key)
			}
		}
		if required, ok := spec.Parameters["required"].([]any); ok {
			for _, name := range required {
				if name == "background" {
					return nil, fmt.Errorf("tool %q: background argument is reserved", spec.Name)
				}
			}
		}
		props, _ := spec.Parameters["properties"].(map[string]any)
		if props == nil {
			props = map[string]any{}
			spec.Parameters["properties"] = props
		}
		if _, ok := props["background"]; ok {
			return nil, fmt.Errorf("tool %q: background argument is reserved", spec.Name)
		}
		props["background"] = map[string]any{"type": "boolean", "description": "Run in the background and return a handle immediately. Omit or use false to wait for the result."}
	}
	return executionTool{inner: registered.inner, foreground: required, executionPolicy: executionPolicy{options: options, spec: spec, base: registered.spec, input: registered.input}}, nil
}
func (t executionTool) Definition() Definition {
	return cloneDefinition(t.spec)
}
func (t executionTool) Execute(ctx Context, args json.RawMessage) (Result, error) {
	return t.inner.Execute(ctx, args)
}
func (t executionTool) RequiresForeground() bool             { return t.foreground || requiresForeground(t.inner) }
func (t executionPolicy) ExecutionOptions() ExecutionOptions { return t.options }
func (t executionPolicy) PrepareArguments(args json.RawMessage) (json.RawMessage, bool, error) {
	background := t.options.Mode == BackgroundOnly
	if t.options.Mode == ModelChoice {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(args, &fields); err != nil || fields == nil {
			return nil, false, fmt.Errorf("arguments must be an object")
		}
		if raw, ok := fields["background"]; ok {
			raw = bytes.TrimSpace(raw)
			if !bytes.Equal(raw, []byte("true")) && !bytes.Equal(raw, []byte("false")) {
				return nil, false, fmt.Errorf("background must be a boolean")
			}
			background = bytes.Equal(raw, []byte("true"))
			delete(fields, "background")
			var err error
			args, err = json.Marshal(fields)
			if err != nil {
				return nil, false, err
			}
		}
	}
	if err := validateArguments(t.spec.Name, args, t.input); err != nil {
		return nil, false, err
	}
	return args, background, nil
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
