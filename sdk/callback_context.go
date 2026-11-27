package sdk

import (
	"context"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tracing"

	"github.com/tfukaza/zenloop/sdk/agentctx"
)

func (a *Session) emitWorkEvent(ctx context.Context, taskID string, e diagnosticEvent) {
	if a.session.tracing == nil {
		return
	}
	attrs := map[string]string{"agent_id": a.id, "parent_id": a.parentID, "session_id": a.session.id, "task_id": taskID, "tool": e.ToolName, "call_id": e.CallID, "work_id": e.WorkID, "outcome": traceOutcome(e.Err), "stage": e.Stage}
	if e.Err != nil {
		if text, keep := a.session.tracing.Capture(ctx, "error", traceOutcome(e.Err)); keep {
			attrs["content.error"] = text
		}
	}
	measurements := traceUsage(e.Usage)
	measurements["duration_s"] = e.Duration.Seconds()
	measurements["model_call"] = float64(e.ModelCall)
	if e.InputTokenCount.Known {
		measurements["input_token_count"] = float64(e.InputTokenCount.Tokens)
	}
	attrs["input_token_count_accuracy"] = e.InputTokenCount.Accuracy
	attrs["input_token_count_source"] = e.InputTokenCount.Source
	if e.Delivery != nil {
		attrs["delivery_reason"] = string(e.Delivery.Reason)
		measurements["delivery_count"] = float64(e.Delivery.Count)
		measurements["delivery_bytes"] = float64(e.Delivery.Bytes)
	}
	a.session.tracing.Emit(ctx, tracing.Event{Kind: string(e.Kind), Attributes: attrs, Measurements: measurements})
}

func (a *Session) callbackAgentContext() *agentctx.Agent {
	return a.agentContext(a.configuration())
}

func (a *Session) agentContext(d *preparedDefinition) *agentctx.Agent {
	return &agentctx.Agent{ClientSet: d.clients, ParentID: a.parentID, BackgroundWork: a.Background(), ID: a.id, Name: d.name, Description: d.description, Parameters: d.parameters, Subagents: subagentInfos(d), Session: &agentctx.Session{ID: a.session.id, WorkingDir: a.session.WorkingDir()}}
}

// ContextEditContext carries the idle editing scope. Its Editor expires when the
// callback returns; its context is canceled by the caller or session shutdown.
type ContextEditContext struct {
	context.Context
	Agent  *agentctx.Agent
	Editor *ContextEditor
}

// Clients returns the invoking agent's immutable provider client registry.
func (c ContextEditContext) Clients() *model.ClientSet { return c.Agent.Clients() }
