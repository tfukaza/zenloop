package testkit

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/tfukaza/zenloop/sdk/tracing"
)

type RuntimeTraceRecorder struct {
	tracing.ProcessorBase
	Mu           sync.Mutex
	Starts, Ends []tracing.SpanSnapshot
	Events       []tracing.Event
	Order        []string
	TraceEnds    int
	Shutdowns    atomic.Int32
}

func (r *RuntimeTraceRecorder) OnSpanStart(_ context.Context, s tracing.SpanSnapshot) {
	r.Mu.Lock()
	defer r.Mu.Unlock()
	r.Starts = append(r.Starts, s)
}

func (r *RuntimeTraceRecorder) OnSpanEnd(_ context.Context, s tracing.SpanSnapshot) {
	r.Mu.Lock()
	defer r.Mu.Unlock()
	r.Ends = append(r.Ends, s)
	r.Order = append(r.Order, s.Kind)
}

func (r *RuntimeTraceRecorder) OnEvent(_ context.Context, e tracing.Event) {
	r.Mu.Lock()
	defer r.Mu.Unlock()
	r.Events = append(r.Events, e)
}

func (r *RuntimeTraceRecorder) OnTraceEnd(context.Context, tracing.TraceSnapshot) {
	r.Mu.Lock()
	defer r.Mu.Unlock()
	r.TraceEnds++
	r.Order = append(r.Order, "trace")
}

func (r *RuntimeTraceRecorder) Shutdown(context.Context) error { r.Shutdowns.Add(1); return nil }
