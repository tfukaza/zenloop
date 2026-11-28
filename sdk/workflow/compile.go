package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
)

// ResolveTarget resolves a source-relative reference to an opaque ID and definition.
type ResolveTarget func(ctx context.Context, source, reference string) (string, RunTarget, error)

// Compile resolves a workflow graph supplied by the host and validates the program.
func Compile(ctx context.Context, root string, flow Workflow, resolve ResolveTarget) (*Program, error) {
	if ctx == nil || root == "" || resolve == nil {
		return nil, fmt.Errorf("workflow context, root, and resolver are required")
	}
	program := &Program{Root: root, Targets: map[string]RunTarget{}}
	var add func(string, RunTarget) error
	add = func(id string, target RunTarget) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, known := program.Targets[id]; known {
			return nil
		}
		raw, err := json.Marshal(target)
		if err != nil {
			return fmt.Errorf("%s: %w", id, err)
		}
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		var owned RunTarget
		if err := dec.Decode(&owned); err != nil {
			return err
		}
		program.Targets[id] = owned
		if owned.Workflow == nil {
			return nil
		}
		return WalkSteps(owned.Workflow.Steps, func(step Step) error {
			if step.Invoke == nil {
				return nil
			}
			child, definition, err := resolve(ctx, id, step.Invoke.Definition)
			if err != nil {
				return err
			}
			if child == "" {
				return fmt.Errorf("target %q has no ID", step.Invoke.Definition)
			}
			step.Invoke.Definition = child
			return add(child, definition)
		})
	}
	if err := add(root, RunTarget{Workflow: &flow}); err != nil {
		return nil, err
	}
	if err := program.Validate(); err != nil {
		return nil, err
	}
	return program, nil
}
