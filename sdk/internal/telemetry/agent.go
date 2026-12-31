// Package telemetry records SDK runtime diagnostics through the tracing API.
package telemetry

import (
	"context"

	"github.com/tfukaza/zenloop/sdk/tracing"
)

// Agent accumulates a single live agent's measurements. Call FinishTask under
// the agent lock and End after joining its work.
type Agent struct {
	span          *tracing.Span
	tasksFinished int
	modelCalls    int
	taskToolCalls int
}

// Start binds the agent lifetime span to its context.
func (a *Agent) Start(ctx context.Context, provider *tracing.Provider, id, parentID string) context.Context {
	operation := tracing.Operation{Name: id, Kind: tracing.KindSession}
	if parentID != "" {
		operation.Attributes = map[string]string{"parent_id": parentID}
	}
	ctx, a.span = provider.StartSpan(ctx, operation)
	return ctx
}

// FinishTask records one admitted task's terminal accounting.
func (a *Agent) FinishTask(modelCalls, toolCalls int) {
	if a.span == nil {
		return
	}
	a.tasksFinished++
	a.modelCalls += modelCalls
	a.taskToolCalls += toolCalls
}

// End publishes the agent's final measurements and cleanup outcome.
func (a *Agent) End(outcome string) {
	if a.span == nil {
		return
	}
	a.span.End(tracing.Result{
		Outcome: outcome,
		Measurements: map[string]float64{
			"tasks_finished":  float64(a.tasksFinished),
			"model_calls":     float64(a.modelCalls),
			"task_tool_calls": float64(a.taskToolCalls),
		},
	})
}
