package tool

import (
	"encoding/json"
	"fmt"

	"github.com/tfukaza/zenloop/internal/toolschema"

	"github.com/tfukaza/zenloop/sdk/internal/jsonsnapshot"
)

// register freezes one tool binding. Existing bindings are immutable and reusable.
func register(t Tool) (resultTool, error) {
	if t == nil {
		return resultTool{}, fmt.Errorf("nil tool")
	}
	if registered, ok := t.(resultTool); ok {
		return registered, nil
	}
	d := t.Definition()
	if !validName.MatchString(d.Name) {
		return resultTool{}, fmt.Errorf("invalid tool name %q", d.Name)
	}
	if d.Parameters["type"] != "object" {
		return resultTool{}, fmt.Errorf("tool %q parameters must be an object schema", d.Name)
	}
	if d.OutputSchema["type"] != "object" {
		return resultTool{}, fmt.Errorf("tool %q output schema must be an object schema", d.Name)
	}
	var frozen Definition
	if err := jsonsnapshot.Freeze(d, &frozen); err != nil {
		return resultTool{}, fmt.Errorf("tool %q schema: %w", d.Name, err)
	}
	frozen.DescriptionCallback = d.DescriptionCallback
	input, err := toolschema.Compile(frozen.Name, frozen.Parameters)
	if err != nil {
		return resultTool{}, fmt.Errorf("tool %q schema: %w", d.Name, err)
	}
	output, err := toolschema.Compile(frozen.Name+"-output", frozen.OutputSchema)
	if err != nil {
		return resultTool{}, fmt.Errorf("tool %q output schema: %w", d.Name, err)
	}
	return resultTool{inner: t, spec: frozen, input: input, schema: output}, nil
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
	required := requiresForeground(implementation)
	if required && registered.ExecutionOptions().Mode != ForegroundOnly {
		return nil, fmt.Errorf("tool requires foreground execution")
	}
	policy, base, err := bindingPolicy(registered)
	if err != nil {
		return nil, err
	}
	registered.inner = reboundTool{implementation: Implementation(implementation), policy: policy, spec: registered.spec, base: base, foreground: required || registered.RequiresForeground()}
	return registered, nil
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
func (t reboundTool) Execute(ctx Context, args json.RawMessage) (json.RawMessage, error) {
	return t.implementation.Execute(ctx, args)
}
func (t reboundTool) ExecutionOptions() ExecutionOptions {
	if t.policy != nil {
		return t.policy.ExecutionOptions()
	}
	return ExecutionOptions{}
}
func (t reboundTool) PrepareArguments(args json.RawMessage) (json.RawMessage, bool, error) {
	if t.policy != nil {
		return t.policy.PrepareArguments(args)
	}
	return args, false, nil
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
func bindingPolicy(t resultTool) (ExecutionConfigured, Definition, error) {
	switch inner := t.inner.(type) {
	case executionTool:
		return inner.executionPolicy, inner.base, nil
	case reboundTool:
		return inner.policy, inner.base, nil
	}
	policy, _ := t.inner.(ExecutionConfigured)
	base := t.spec
	if custom, ok := t.inner.(interface{ ExecutionBase() Tool }); ok {
		definition := custom.ExecutionBase().Definition()
		if err := jsonsnapshot.Freeze(definition, &base); err != nil {
			return nil, Definition{}, fmt.Errorf("tool %q execution base: %w", t.spec.Name, err)
		}
		base.DescriptionCallback = definition.DescriptionCallback
	}
	return policy, base, nil
}
