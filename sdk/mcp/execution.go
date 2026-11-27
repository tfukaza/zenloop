package mcp

import (
	"encoding/json"
	"fmt"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/work"
	"maps"
)

// WithExecution preserves arbitrary remote schemas by nesting model-choice arguments.
func (t remoteTool) WithExecution(options tool.ExecutionOptions) (tool.Tool, error) {
	if options.Mode < tool.ForegroundOnly || options.Mode > tool.ModelChoice || options.Timeout < 0 || options.Lifetime < work.SessionLifetime || options.Lifetime > work.TaskLifetime {
		return nil, fmt.Errorf("invalid MCP execution options")
	}
	spec := t.spec
	if options.Mode == tool.ModelChoice {
		input := maps.Clone(t.spec.Parameters)
		if _, ok := input["$id"]; !ok {
			input["$id"] = "https://zenloop.invalid/mcp/" + t.spec.Name
		}
		spec.Parameters = map[string]any{"type": "object", "properties": map[string]any{"arguments": input, "background": map[string]any{"type": "boolean"}}, "required": []string{"arguments"}, "additionalProperties": false}
	}
	return scheduledRemote{remoteTool: t, options: options, spec: spec}, nil
}

type scheduledRemote struct {
	remoteTool
	options tool.ExecutionOptions
	spec    tool.Definition
}

func (t scheduledRemote) Definition() tool.Definition             { return t.spec }
func (t scheduledRemote) ExecutionOptions() tool.ExecutionOptions { return t.options }
func (t scheduledRemote) PrepareArguments(raw json.RawMessage) (json.RawMessage, bool, error) {
	if t.options.Mode != tool.ModelChoice {
		return raw, t.options.Mode == tool.BackgroundOnly, nil
	}
	var in struct {
		Arguments  json.RawMessage `json:"arguments"`
		Background bool            `json:"background"`
	}
	if e := tool.DecodeArguments(raw, &in); e != nil {
		return nil, false, e
	}
	return in.Arguments, in.Background, nil
}
