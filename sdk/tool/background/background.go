// Package background implements tools for inspecting, waiting on, and canceling background work.
package background

import (
	"fmt"

	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/work"
)

//go:generate go run github.com/tfukaza/zenloop/sdk/cmd/zenloop-toolgen .

// BackgroundTools returns a fresh set of optional background management tools.
func BackgroundTools() []tool.Tool {
	return []tool.Tool{WaitTool{}, WaitAgent{}, ListBackground{}, CancelBackground{}}
}

const (
	WaitToolName        = "wait_tool"
	WaitToolDescription = "Wait for a background tool. Its output is delivered automatically in a background-result message. Canceling the wait does not cancel the tool."
)

type WaitTool struct{}

// WaitToolInput identifies the background tool run to wait for.
type WaitToolInput struct {
	ToolRunID string `json:"tool_run_id" description:"Background tool run ID"`
}

func (WaitTool) Run(ctx tool.Context, input WaitToolInput) (*work.Info, error) {
	return waitBackground(ctx, input.ToolRunID, work.ToolKind)
}

const (
	WaitAgentName        = "wait_agent"
	WaitAgentDescription = "Wait for a directly spawned agent task. Its result is delivered automatically. Canceling the wait does not cancel the agent."
)

type WaitAgent struct{}

// WaitAgentInput identifies the spawned agent task to wait for.
type WaitAgentInput struct {
	TaskID string `json:"task_id" description:"Spawned agent task ID"`
}

func (WaitAgent) Run(ctx tool.Context, input WaitAgentInput) (*work.Info, error) {
	return waitBackground(ctx, input.TaskID, work.AgentKind)
}

const (
	ListBackgroundName        = "list_background"
	ListBackgroundDescription = "List directly invoked background tools and agent tasks with their retained statuses."
)

type ListBackground struct{}

type ListBackgroundInput struct{}

// ListBackgroundOutput lists the work directly invoked by the calling agent.
type ListBackgroundOutput struct {
	Work []work.Info `json:"work"`
}

func (ListBackground) Run(ctx tool.Context, _ ListBackgroundInput) (*ListBackgroundOutput, error) {
	if ctx.Work == nil {
		return nil, fmt.Errorf("background control is unavailable")
	}
	return &ListBackgroundOutput{Work: ctx.Work.List()}, nil
}

// ConfigureDefinition removes the empty required list that the generator emits
// for an input without required fields; the published parameters omit it.
func (ListBackground) ConfigureDefinition(d *tool.Definition) { delete(d.Parameters, "required") }

const (
	CancelBackgroundName        = "cancel_background"
	CancelBackgroundDescription = "Request cancellation of directly invoked background work by ID."
)

type CancelBackground struct{}

type CancelBackgroundInput struct {
	ID string `json:"id" description:"Background work ID"`
}

func (CancelBackground) Run(ctx tool.Context, input CancelBackgroundInput) (*work.Info, error) {
	h, err := lookupBackground(ctx, input.ID)
	if err != nil {
		return nil, err
	}
	h.Cancel()
	info := h.Snapshot()
	return &info, nil
}

func waitBackground(ctx tool.Context, id string, kind work.Kind) (*work.Info, error) {
	h, err := lookupBackground(ctx, id)
	if err != nil {
		return nil, err
	}
	if h.Snapshot().Kind != kind {
		return nil, fmt.Errorf("work %q has the wrong kind", id)
	}
	select {
	case <-h.Done():
		info := h.Snapshot()
		return &info, nil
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

func (WaitTool) RequiresForeground() bool         { return true }
func (WaitAgent) RequiresForeground() bool        { return true }
func (ListBackground) RequiresForeground() bool   { return true }
func (CancelBackground) RequiresForeground() bool { return true }
