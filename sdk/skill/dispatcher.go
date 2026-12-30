package skill

import (
	"encoding/json"
	"fmt"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
)

// Dispatcher is bound to an agent's permitted compiled skills at registration.
type Dispatcher struct{ Catalog *Catalog }

// RunSkillScriptName is the name of the compiled script dispatcher.
const RunSkillScriptName = "run_skill_script"

func (d Dispatcher) Definition() tool.Definition {
	return tool.Definition{Name: RunSkillScriptName, Description: "Run an assigned compiled skill script using its documented JSON arguments.", Parameters: map[string]any{"type": "object", "properties": map[string]any{"skill": map[string]any{"type": "string"}, "script": map[string]any{"type": "string"}, "arguments": map[string]any{"type": "object"}}, "required": []any{"skill", "script", "arguments"}, "additionalProperties": false}, OutputSchema: map[string]any{"type": "object"}}
}

func (d Dispatcher) PrepareInvocation(raw json.RawMessage) (tool.PreparedCall, error) {
	var in struct {
		Skill     string          `json:"skill"`
		Script    string          `json:"script"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := tool.DecodeArguments(raw, &in); err != nil {
		return tool.PreparedCall{}, err
	}
	if d.Catalog == nil {
		return tool.PreparedCall{}, fmt.Errorf("compiled scripts unavailable")
	}
	s, ok := d.Catalog.byName[in.Skill]
	if !ok {
		return tool.PreparedCall{}, fmt.Errorf("unknown or inaccessible skill %q", in.Skill)
	}
	prepared, err := s.scripts.PrepareCall(model.NewToolCall(model.ToolCallInput{ID: "script", Name: in.Script, Arguments: in.Arguments}))
	if err != nil {
		return tool.PreparedCall{}, err
	}
	prepared.DispatchAttributes = map[string]string{"skill": in.Skill, "script": in.Script}
	return prepared, nil
}

func (d Dispatcher) Execute(c tool.Context, raw json.RawMessage) (tool.Result, error) {
	p, err := d.PrepareInvocation(raw)
	if err != nil {
		return tool.Result{}, err
	}
	return tool.ExecuteForeground(c, p)
}

// RequiresForeground prevents overriding the dispatcher; target scripts own scheduling.
func (Dispatcher) RequiresForeground() bool { return true }

// WithExecution keeps scheduling on the selected script.
func (d Dispatcher) WithExecution(options tool.ExecutionOptions) (tool.Tool, error) {
	if options != (tool.ExecutionOptions{}) {
		return nil, fmt.Errorf("configure execution on the skill script")
	}
	return d, nil
}
