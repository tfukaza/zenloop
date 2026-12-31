package sdk

import (
	"context"
	"time"

	"github.com/tfukaza/zenloop/sdk/internal/telemetry"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tracing"
)

// diagnosticEvent carries body-free runtime diagnostics for native processors.
type diagnosticEvent struct {
	Stage    string
	Delivery *deliveryEvent
	WorkID   string

	Kind       string
	ModelCall  int
	ModelCalls int
	ToolCalls  int
	CallID     string
	ToolName   string

	Duration        time.Duration
	InputTokenCount model.TokenCount
	Usage           model.Usage
	Err             error
}

// deliveryEvent describes a body-free batch outcome. Bytes counts original bodies.
type deliveryEvent struct {
	Reason DeliveryReason
	Count  int
	Bytes  int
}

func (a *Session) emitWorkEvent(ctx context.Context, taskID string, e diagnosticEvent) {
	if a.runtime.tracing == nil {
		return
	}
	attrs := map[string]string{"agent_id": a.id, "parent_id": a.parentID, "session_id": a.runtime.id, "task_id": taskID, "tool": e.ToolName, "call_id": e.CallID, "work_id": e.WorkID, "outcome": tracing.Outcome(e.Err), "stage": e.Stage}
	if e.Err != nil {
		if text, keep := a.runtime.tracing.Capture(ctx, tracing.ContentError, e.Err.Error()); keep {
			attrs[tracing.ContentAttributePrefix+tracing.ContentError] = text
		}
	}
	measurements := telemetry.Usage(e.Usage)
	measurements["duration_s"] = e.Duration.Seconds()
	if e.Kind == tracing.EventTaskEnd {
		measurements["model_calls"] = float64(e.ModelCalls)
		measurements["tool_calls"] = float64(e.ToolCalls)
	} else {
		measurements["model_call"] = float64(e.ModelCall)
	}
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
	a.runtime.tracing.Emit(ctx, tracing.Event{Kind: string(e.Kind), Attributes: attrs, Measurements: measurements})
}

// emitDeliveryEvent checks tracing itself so that an untraced delivery does not
// allocate the event's heap copy.
func (a *Session) emitDeliveryEvent(ctx context.Context, taskID string, kind string, delivery deliveryEvent, err error) {
	if a.runtime.tracing == nil {
		return
	}
	event := delivery
	a.emitWorkEvent(ctx, taskID, diagnosticEvent{Kind: kind, Delivery: &event, Err: err})
}
