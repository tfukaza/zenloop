package code

import (
	"fmt"
	"maps"
	"slices"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/builtin"
)

type builtinTool struct {
	build          func(Bindings) (tool.Tool, error)
	foregroundOnly bool
}

var builtinTools = map[string]builtinTool{
	"fork_agent": {foregroundOnly: true, build: func(Bindings) (tool.Tool, error) { return sdk.ForkAgentTool(), nil }},
	"view_image": {build: func(Bindings) (tool.Tool, error) { return builtin.ViewImage{}, nil }},
	"read":       {build: func(Bindings) (tool.Tool, error) { return builtin.ReadFile{}, nil }},
	"write":      {build: func(Bindings) (tool.Tool, error) { return builtin.WriteFile{}, nil }},
	"edit":       {build: func(Bindings) (tool.Tool, error) { return builtin.EditFile{}, nil }},
	"search":     {build: func(Bindings) (tool.Tool, error) { return builtin.Search{}, nil }},
	"glob":       {build: func(Bindings) (tool.Tool, error) { return builtin.Glob{}, nil }},
	"bash": {build: func(cfg Bindings) (tool.Tool, error) {
		if cfg.Sandbox != nil {
			return cfg.Sandbox.ShellTool(), nil
		}
		return builtin.Shell{}, nil
	}},
	"execute_code": {build: func(cfg Bindings) (tool.Tool, error) {
		if cfg.Sandbox == nil {
			return nil, fmt.Errorf("execute_code requires host sandbox configuration")
		}
		return cfg.Sandbox.CodeTool(), nil
	}},
	"wait_tool":         {foregroundOnly: true, build: func(Bindings) (tool.Tool, error) { return builtin.WaitTool{}, nil }},
	"wait_agent":        {foregroundOnly: true, build: func(Bindings) (tool.Tool, error) { return builtin.WaitAgent{}, nil }},
	"list_background":   {foregroundOnly: true, build: func(Bindings) (tool.Tool, error) { return builtin.ListBackground{}, nil }},
	"cancel_background": {foregroundOnly: true, build: func(Bindings) (tool.Tool, error) { return builtin.CancelBackground{}, nil }},
}

var executionModes = map[string]tool.ExecutionMode{
	"foreground-only": tool.ForegroundOnly,
	"background-only": tool.BackgroundOnly,
	"model-choice":    tool.ModelChoice,
}

// ToolNames returns an owned, sorted list of selectable harness tools.
// Listing does not construct tools, read configuration, or start resources.
func ToolNames() []string { return slices.Sorted(maps.Keys(builtinTools)) }

func BuildTool(name string, cfg Bindings) (tool.Tool, error) {
	for _, t := range cfg.Tools {
		if t.Definition().Name == name {
			return t, nil
		}
	}
	entry, ok := builtinTools[name]
	if !ok {
		return nil, fmt.Errorf("unknown built-in tool %q", name)
	}
	return entry.build(cfg)
}

// defaultViewImage marks the harness-owned default selection across parameter updates.
type defaultViewImage struct{ tool.Tool }
