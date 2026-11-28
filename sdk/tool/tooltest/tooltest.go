// Package tooltest supplies configurable generated tools for deterministic SDK tests.
package tooltest

import (
	"encoding/json"
	"fmt"

	"github.com/tfukaza/zenloop/sdk/tool"
)

const (
	FixtureName        = "fixture"
	FixtureDescription = "Execute a controlled test function with a runtime-defined contract."
)

type Fixture struct {
	Spec tool.Definition
	Fn   func(tool.Context, json.RawMessage) (json.RawMessage, error)
}

func (t Fixture) Run(ctx tool.Context, args json.RawMessage) (json.RawMessage, error) {
	if t.Fn == nil {
		return nil, fmt.Errorf("tool %q has no implementation", t.Spec.Name)
	}
	return t.Fn(ctx, args)
}

func (t Fixture) ConfigureDefinition(d *tool.Definition) { *d = t.Spec }

//go:generate go run github.com/tfukaza/zenloop/sdk/cmd/zenloop-toolgen .
func New[Input, Output any](name, description string, fn func(tool.Context, Input) (Output, error), options ...Option) (tool.Tool, error) {
	input, err := tool.Schema[Input]()
	if err != nil {
		return nil, fmt.Errorf("input: %w", err)
	}
	output, err := tool.Schema[Output]()
	if err != nil {
		return nil, fmt.Errorf("output: %w", err)
	}
	if input["type"] != "object" || output["type"] != "object" {
		return nil, fmt.Errorf("input and output must be structs or string-keyed maps")
	}
	if fn == nil {
		return nil, fmt.Errorf("tool function is required")
	}
	f := Fixture{Spec: tool.Definition{Name: name, Description: description, Parameters: input, OutputSchema: output}, Fn: func(ctx tool.Context, raw json.RawMessage) (json.RawMessage, error) {
		var args Input
		if err := tool.DecodeArguments(raw, &args); err != nil {
			return nil, err
		}
		value, err := fn(ctx, args)
		b, encodeErr := json.Marshal(value)
		if encodeErr != nil {
			return nil, fmt.Errorf("cannot encode tool result")
		}
		if string(b) == "null" && err != nil {
			return nil, err
		}
		return b, err
	}}
	for _, option := range options {
		f.Spec.DescriptionCallback = option.descriptionCallback
	}
	registry, err := tool.NewRegistry([]tool.Tool{f})
	if err != nil {
		return nil, err
	}
	t, _ := registry.Lookup(name)
	return t, nil
}

// Option configures a typed tool's executable definition.
type Option struct{ descriptionCallback tool.DescriptionCallback }

// WithDescriptionCallback replaces static guidance at rendering time.
func WithDescriptionCallback(callback tool.DescriptionCallback) Option {
	return Option{descriptionCallback: callback}
}
