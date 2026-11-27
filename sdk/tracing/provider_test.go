package tracing_test

import (
	"context"
	"github.com/tfukaza/zenloop/sdk/tracing"
	"sync"
	"testing"
)

type recorder struct {
	tracing.ProcessorBase
	mu    sync.Mutex
	spans []tracing.SpanSnapshot
}

func (r *recorder) OnSpanEnd(_ context.Context, s tracing.SpanSnapshot) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.spans = append(r.spans, s)
}
func TestParentageAndExactlyOnceCompletion(t *testing.T) {
	r := new(recorder)
	p, err := tracing.NewProvider(tracing.Config{Processors: []tracing.Processor{r}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, trace := p.StartTrace(t.Context(), "session")
	ctx, parent := p.StartSpan(ctx, tracing.Operation{Name: "task", Kind: "task"})
	_, child := p.StartSpan(ctx, tracing.Operation{Name: "tool", Kind: "tool"})
	parent.End(tracing.Result{Outcome: "success"})
	child.End(tracing.Result{Outcome: "success"})
	child.End(tracing.Result{})
	trace.End()
	if err := p.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(r.spans) != 2 {
		t.Fatalf("completed spans=%d", len(r.spans))
	}
	a, b := r.spans[0], r.spans[1]
	if a.Context.TraceID != b.Context.TraceID || b.Parent.SpanID != a.Context.SpanID || a.Context.SpanID == b.Context.SpanID {
		t.Fatal("incorrect trace hierarchy")
	}
	if a.Duration < 0 || b.EndedAt.Before(b.StartedAt) {
		t.Fatal("invalid timing")
	}
}
func TestNilProviderPreservesCancellation(t *testing.T) {
	var p *tracing.Provider
	ctx, cancel := context.WithCancel(t.Context())
	next, span := p.StartSpan(ctx, tracing.Operation{})
	cancel()
	if next.Err() != context.Canceled {
		t.Fatal("lost cancellation")
	}
	span.End(tracing.Result{})
}
