package builtin

import (
	"encoding/json"
	"fmt"

	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/work"
)

// BackgroundTools returns a fresh set of optional background management tools.
func BackgroundTools() []tool.Tool {
	return []tool.Tool{WaitTool{}, WaitAgent{}, ListBackground{}, CancelBackground{}}
}

const (
	WaitToolName        = "wait_tool"
	WaitToolDescription = "Wait for a background tool. Its output is delivered automatically in a background-result message. Canceling the wait does not cancel the tool."
)

// zenloop:input-schema schemas/wait_tool.input.json
// zenloop:output-schema schemas/wait_tool.output.json
type WaitTool struct{}

func (WaitTool) Run(ctx tool.Context, args json.RawMessage) (json.RawMessage, error) {
	return waitBackground(ctx, args, work.ToolKind)
}

const (
	WaitAgentName        = "wait_agent"
	WaitAgentDescription = "Wait for a directly spawned agent task. Its result is delivered automatically. Canceling the wait does not cancel the agent."
)

// zenloop:input-schema schemas/wait_agent.input.json
// zenloop:output-schema schemas/wait_agent.output.json
type WaitAgent struct{}

func (WaitAgent) Run(ctx tool.Context, args json.RawMessage) (json.RawMessage, error) {
	return waitBackground(ctx, args, work.AgentKind)
}

const (
	ListBackgroundName        = "list_background"
	ListBackgroundDescription = "List directly invoked background tools and agent tasks with their retained statuses."
)

// zenloop:input-schema schemas/list_background.input.json
// zenloop:output-schema schemas/list_background.output.json
type ListBackground struct{}

type ListBackgroundInput struct{}

func (ListBackground) Run(ctx tool.Context, empty ListBackgroundInput) (json.RawMessage, error) {

	if ctx.Work == nil {
		return nil, fmt.Errorf("background control is unavailable")
	}
	return backgroundJSON(map[string]any{"work": ctx.Work.List()})
}

const (
	CancelBackgroundName        = "cancel_background"
	CancelBackgroundDescription = "Request cancellation of directly invoked background work by ID."
)

// zenloop:input-schema schemas/cancel_background.input.json
// zenloop:output-schema schemas/cancel_background.output.json
type CancelBackground struct{}

type CancelBackgroundInput struct {
	ID string `json:"id"`
}

func (CancelBackground) Run(ctx tool.Context, v CancelBackgroundInput) (json.RawMessage, error) {

	h, err := lookupBackground(ctx, v.ID)
	if err != nil {
		return nil, err
	}
	h.Cancel()
	return backgroundJSON(h.Snapshot())
}

func waitBackground(ctx tool.Context, raw json.RawMessage, kind work.Kind) (json.RawMessage, error) {
	var args struct {
		ToolRunID string `json:"tool_run_id"`
		TaskID    string `json:"task_id"`
	}
	if err := tool.DecodeArguments(raw, &args); err != nil {
		return nil, err
	}
	id := args.ToolRunID
	if kind == work.AgentKind {
		id = args.TaskID
	}
	h, err := lookupBackground(ctx, id)
	if err != nil {
		return nil, err
	}
	if h.Snapshot().Kind != kind {
		return nil, fmt.Errorf("work %q has the wrong kind", id)
	}
	select {
	case <-h.Done():
		return backgroundJSON(h.Snapshot())
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
func lookupBackground(ctx tool.Context, id string) (work.Handle, error) {
	if ctx.Work == nil {
		return nil, fmt.Errorf("background control is unavailable")
	}
	h, ok := ctx.Work.Lookup(id)
	if !ok {
		return nil, fmt.Errorf("unknown directly invoked work %q", id)
	}
	return h, nil
}
func backgroundJSON(value any) (json.RawMessage, error) { return json.Marshal(value) }

func (WaitTool) RequiresForeground() bool         { return true }
func (WaitAgent) RequiresForeground() bool        { return true }
func (ListBackground) RequiresForeground() bool   { return true }
func (CancelBackground) RequiresForeground() bool { return true }
