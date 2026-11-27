// Package locking demonstrates optional application-owned tool coordination.
package locking

import (
	"encoding/json"
	"fmt"

	"github.com/tfukaza/zenloop/sdk/tool"
)

// WithGate wraps a tool using a shared, capacity-one semaphore. Supply the same
// gate to tools/sessions that must take turns. Context cancellation interrupts
// waiting for the gate. This coordinates only users of this gate in this process.
func WithGate(t tool.Tool, gate chan struct{}) (tool.Tool, error) {
	if t == nil || cap(gate) != 1 {
		return nil, fmt.Errorf("a tool and capacity-one gate are required")
	}
	return gatedTool{Spec: t.Definition(), Fn: func(ctx tool.Context, args json.RawMessage) (tool.Result, error) {
		select {
		case gate <- struct{}{}:
		case <-ctx.Done():
			return tool.Result{}, ctx.Err()
		}
		defer func() { <-gate }()
		if err := ctx.Err(); err != nil {
			return tool.Result{}, err
		}
		return t.Execute(ctx, args)
	}}, nil
}

const (
	gatedToolName        = "gated_tool"
	gatedToolDescription = "Execute a runtime-configured tool contract."
)

type gatedTool struct {
	Spec tool.Definition
	Fn   func(tool.Context, json.RawMessage) (tool.Result, error)
}

func (t gatedTool) Run(ctx tool.Context, args json.RawMessage) (tool.Result, error) {
	if t.Fn == nil {
		return tool.Result{}, fmt.Errorf("tool %q has no implementation", t.Spec.Name)
	}
	return t.Fn(ctx, args)
}

func (t gatedTool) ConfigureDefinition(d *tool.Definition) { *d = t.Spec }
