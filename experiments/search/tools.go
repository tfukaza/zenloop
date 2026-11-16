package main

import (
	"encoding/json"
	"fmt"

	"github.com/tfukaza/zenloop/sdk/tool"
)

const (
	mainTool1Name        = "mainTool1"
	mainTool1Description = "Execute a runtime-configured tool contract."
)

type mainTool1 struct {
	Spec tool.Definition
	Fn   func(tool.Context, json.RawMessage) (json.RawMessage, error)
}

func (t mainTool1) Run(ctx tool.Context, args json.RawMessage) (json.RawMessage, error) {
	if t.Fn == nil {
		return nil, fmt.Errorf("tool %q has no implementation", t.Spec.Name)
	}
	return t.Fn(ctx, args)
}

func (t mainTool1) ConfigureDefinition(d *tool.Definition) { *d = t.Spec }
