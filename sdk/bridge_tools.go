package sdk

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/tool"
)

func allowsBridgeTool(d *preparedDefinition, name string) bool {
	if !d.policy.Tools.permits(name) || !d.ceiling.Tools.permits(name) {
		return false
	}
	if name == skill.LoadSkillName || name == skill.RunSkillScriptName {
		_, bound := d.tools.Lookup(name)
		return bound
	}
	selected, registered := d.selected.Tools[name]
	return !registered || selected
}

func (a *Session) invokeBridgeTool(ctx context.Context, d *preparedDefinition, taskID string, registry *tool.Registry, call model.ToolCall) (tool.Result, error) {
	if !allowsBridgeTool(d, call.Name()) {
		return tool.Result{}, fmt.Errorf("tool %q is not permitted", call.Name())
	}
	if _, ok := registry.Lookup(call.Name()); !ok {
		return tool.Result{}, fmt.Errorf("tool %q is not in the bridge catalog", call.Name())
	}
	if bound, ok := d.tools.Lookup(call.Name()); ok {
		var err error
		registry, err = tool.NewRegistry([]tool.Tool{bound})
		if err != nil {
			return tool.Result{}, err
		}
	}
	prepared, err := registry.PrepareCall(call)
	if err != nil {
		return tool.Result{}, err
	}
	if prepared.Background {
		run, err := a.startTool(d, call, prepared)
		if err != nil {
			return tool.Result{}, err
		}
		data, err := json.Marshal(map[string]any{"tool_run_id": run.ID()})
		return tool.Result{Data: data}, err
	}
	timeout := d.parameters.ToolTimeout
	if prepared.Options.Timeout > 0 {
		timeout = prepared.Options.Timeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	data, err, _ := a.executeTool(ctx, d, taskID, "", call, prepared.Tool, slices.Clone(prepared.Arguments))
	return data, err
}
