package tracing_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/tracing"
)

type callbacks struct {
	tracing.ProcessorBase
	traceStart func(context.Context, tracing.TraceSnapshot)
	traceEnd   func(context.Context, tracing.TraceSnapshot)
	start      func(context.Context, tracing.SpanSnapshot)
	end        func(context.Context, tracing.SpanSnapshot)
	event      func(context.Context, tracing.Event)
	flush      func(context.Context) error
	shutdown   func(context.Context) error
}

func (c *callbacks) OnTraceStart(ctx context.Context, s tracing.TraceSnapshot) {
	if c.traceStart != nil {
		c.traceStart(ctx, s)
	}
}
func (c *callbacks) OnTraceEnd(ctx context.Context, s tracing.TraceSnapshot) {
	if c.traceEnd != nil {
		c.traceEnd(ctx, s)
	}
}
func (c *callbacks) OnSpanStart(ctx context.Context, s tracing.SpanSnapshot) {
	if c.start != nil {
		c.start(ctx, s)
	}
}
func (c *callbacks) OnSpanEnd(ctx context.Context, s tracing.SpanSnapshot) {
	if c.end != nil {
		c.end(ctx, s)
	}
}
func (c *callbacks) OnEvent(ctx context.Context, e tracing.Event) {
	if c.event != nil {
		c.event(ctx, e)
	}
}
func (c *callbacks) ForceFlush(ctx context.Context) error {
	if c.flush != nil {
		return c.flush(ctx)
	}
	return nil
}
func (c *callbacks) Shutdown(ctx context.Context) error {
	if c.shutdown != nil {
		return c.shutdown(ctx)
	}
	return nil
}

type bridge struct {
	callbacks
	parent func(context.Context) tracing.SpanContext
	bind   func(context.Context, tracing.SpanSnapshot) context.Context
}

func (b *bridge) Parent(ctx context.Context) tracing.SpanContext { return b.parent(ctx) }
func (b *bridge) Bind(ctx context.Context, s tracing.SpanSnapshot) context.Context {
	if b.bind != nil {
		return b.bind(ctx, s)
	}
	return ctx
}

func TestOwnedSnapshotsAndConcurrentEnd(t *testing.T) {
	var starts, ends []tracing.SpanSnapshot
	var events []tracing.Event
	mutate := &callbacks{
		start: func(_ context.Context, s tracing.SpanSnapshot) { s.Operation.Attributes["input"] = "corrupt" },
		end: func(_ context.Context, s tracing.SpanSnapshot) {
			s.Operation.Attributes["input"] = "corrupt"
			s.Result.Attributes["output"] = "corrupt"
			s.Measurements["count"] = 99
		},
		event: func(_ context.Context, e tracing.Event) {
			e.Attributes["event"] = "corrupt"
			e.Measurements["count"] = 99
		},
	}
	observe := &callbacks{
		start: func(_ context.Context, s tracing.SpanSnapshot) { starts = append(starts, s) },
		end:   func(_ context.Context, s tracing.SpanSnapshot) { ends = append(ends, s) },
		event: func(_ context.Context, e tracing.Event) { events = append(events, e) },
	}
	p, err := tracing.NewProvider(tracing.Config{Processors: []tracing.Processor{mutate, observe}})
	if err != nil {
		t.Fatal(err)
	}
	attrs := map[string]string{"input": "original"}
	ctx, span := p.StartSpan(t.Context(), tracing.Operation{Attributes: attrs})
	attrs["input"] = "caller changed"
	starts[0].Operation.Attributes["input"] = "observer changed"
	p.Emit(ctx, tracing.Event{Attributes: map[string]string{"event": "original"}, Measurements: map[string]float64{"count": 2}})
	result := tracing.Result{Outcome: "success", Attributes: map[string]string{"output": "original"}, Measurements: map[string]float64{"count": 3}}
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() { span.End(result) })
	}
	wg.Wait()
	result.Attributes["output"] = "caller changed"
	result.Measurements["count"] = 100
	if len(ends) != 1 {
		t.Fatalf("end count=%d", len(ends))
	}
	got := ends[0]
	if got.Operation.Attributes["input"] != "original" || got.Result.Attributes["output"] != "original" || got.Measurements["count"] != 3 || got.Outcome != "success" {
		t.Fatalf("aliased snapshot: %#v", got)
	}
	if len(events) != 1 || events[0].Attributes["event"] != "original" || events[0].Measurements["count"] != 2 || events[0].Context != got.Context {
		t.Fatalf("event snapshot=%#v", events)
	}
}

func TestInvalidParentsAndBridgePreservesContext(t *testing.T) {
	for _, parent := range []tracing.SpanContext{{TraceID: "bad", SpanID: "bad"}, {TraceID: strings.Repeat("0", 32), SpanID: strings.Repeat("0", 16)}, {TraceID: strings.Repeat("1", 32), SpanID: "bad"}} {
		t.Run(parent.TraceID+parent.SpanID, func(t *testing.T) {
			p, _ := tracing.NewProvider(tracing.Config{})
			ctx, _ := p.StartSpan(tracing.WithContext(t.Context(), parent), tracing.Operation{})
			c := tracing.Context(ctx)
			if len(c.TraceID) != 32 || c.TraceID == parent.TraceID || len(c.SpanID) != 16 || c.Flags != 1 {
				t.Fatalf("invalid fresh context: %#v", c)
			}
		})
	}
	type key struct{}
	outer, cancel := context.WithCancel(context.WithValue(t.Context(), key{}, "value"))
	defer cancel()
	outer, deadlineCancel := context.WithTimeout(outer, time.Minute)
	defer deadlineCancel()
	parent := tracing.SpanContext{TraceID: strings.Repeat("1", 32), SpanID: strings.Repeat("2", 16), Flags: 0}
	b := &bridge{parent: func(ctx context.Context) tracing.SpanContext {
		if value := ctx.Value(key{}); value != "value" && value != "bound" {
			t.Error("lost parent values")
		}
		return parent
	}, bind: func(ctx context.Context, s tracing.SpanSnapshot) context.Context {
		return context.WithValue(ctx, key{}, "bound")
	}}
	var snapshots []tracing.SpanSnapshot
	b.start = func(_ context.Context, s tracing.SpanSnapshot) { snapshots = append(snapshots, s) }
	p, _ := tracing.NewProvider(tracing.Config{Processors: []tracing.Processor{b}})
	ctx, _ := p.StartSpan(outer, tracing.Operation{})
	nested, _ := p.StartSpan(ctx, tracing.Operation{})
	if tracing.Context(ctx).TraceID != parent.TraceID || tracing.Context(ctx).Flags != 0 || tracing.Context(nested).TraceID != parent.TraceID || ctx.Value(key{}) != "bound" {
		t.Fatal("bridge context lost")
	}
	if snapshots[0].Parent != parent || snapshots[1].Parent != tracing.Context(ctx) {
		t.Fatalf("bridge ancestry: %#v", snapshots)
	}
	wantDeadline, _ := outer.Deadline()
	gotDeadline, _ := ctx.Deadline()
	if wantDeadline != gotDeadline {
		t.Fatal("lost deadline")
	}
	cancel()
	if ctx.Err() != context.Canceled {
		t.Fatal("lost cancellation")
	}
}

func TestPanicsDoNotEscapeOrLeak(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	calls := 0
	panicCallback := func() { panic("private-panic-content") }
	bad := &bridge{parent: func(context.Context) tracing.SpanContext { panicCallback(); return tracing.SpanContext{} }, bind: func(context.Context, tracing.SpanSnapshot) context.Context { panicCallback(); return nil }}
	bad.traceStart = func(context.Context, tracing.TraceSnapshot) { panicCallback() }
	bad.traceEnd = func(context.Context, tracing.TraceSnapshot) { panicCallback() }
	bad.start = func(context.Context, tracing.SpanSnapshot) { panicCallback() }
	bad.end = func(context.Context, tracing.SpanSnapshot) { panicCallback() }
	bad.event = func(context.Context, tracing.Event) { panicCallback() }
	bad.flush = func(context.Context) error { panicCallback(); return nil }
	bad.shutdown = func(context.Context) error { panicCallback(); return nil }
	good := &callbacks{traceStart: func(context.Context, tracing.TraceSnapshot) { calls++ }, traceEnd: func(context.Context, tracing.TraceSnapshot) { calls++ }, start: func(context.Context, tracing.SpanSnapshot) { calls++ }, end: func(context.Context, tracing.SpanSnapshot) { calls++ }, event: func(context.Context, tracing.Event) { calls++ }, flush: func(context.Context) error { calls++; return nil }, shutdown: func(context.Context) error { calls++; return nil }}
	p, _ := tracing.NewProvider(tracing.Config{Processors: []tracing.Processor{bad, good}, Logger: logger})
	ctx, trace := p.StartTrace(t.Context(), "trace")
	ctx, span := p.StartSpan(ctx, tracing.Operation{})
	p.Emit(ctx, tracing.Event{})
	span.End(tracing.Result{})
	trace.End()
	flushErr := p.ForceFlush(t.Context())
	shutdownErr := p.Shutdown(t.Context())
	if flushErr == nil || shutdownErr == nil || calls != 7 {
		t.Fatalf("flush=%v shutdown=%v calls=%d", flushErr, shutdownErr, calls)
	}
	if strings.Contains(logs.String()+flushErr.Error()+shutdownErr.Error(), "private-panic-content") {
		t.Fatal("panic content leaked")
	}
	if logs.Len() == 0 {
		t.Fatal("missing safe diagnostic")
	}
}

func TestShutdownOwnershipAndDeadline(t *testing.T) {
	entered := make(chan struct{})
	exited := make(chan struct{})
	sentinel := errors.New("shutdown failure")
	calls := 0
	c := &callbacks{shutdown: func(ctx context.Context) error { calls++; close(entered); <-ctx.Done(); close(exited); return sentinel }}
	p, _ := tracing.NewProvider(tracing.Config{Processors: []tracing.Processor{c}})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- p.Shutdown(ctx) }()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("shutdown never entered")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) && !errors.Is(err, sentinel) {
			t.Fatalf("error=%v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("shutdown ignored deadline")
	}
	select {
	case <-exited:
	case <-time.After(time.Second):
		t.Fatal("cleanup not finished")
	}
	if err := p.Shutdown(t.Context()); !errors.Is(err, sentinel) {
		t.Fatalf("repeated shutdown=%v", err)
	}
	if err := p.ForceFlush(t.Context()); !errors.Is(err, sentinel) {
		t.Fatalf("flush after shutdown=%v", err)
	}
	if calls != 1 {
		t.Fatalf("shutdown calls=%d", calls)
	}
	original := t.Context()
	next, span := p.StartSpan(original, tracing.Operation{})
	span.End(tracing.Result{})
	if next != original {
		t.Fatal("closed provider bound a span")
	}
}

func TestContentConfigRejectsInvalidLimits(t *testing.T) {
	for _, limits := range []tracing.ContentConfig{{MaxBytesPerField: -1}, {MaxBytesPerRecord: -1}, {MaxBytesPerField: 4097}, {MaxBytesPerRecord: 16385}} {
		if _, err := tracing.NewProvider(tracing.Config{Content: limits}); err == nil {
			t.Errorf("accepted invalid limits: %#v", limits)
		}
	}
	p, err := tracing.NewProvider(tracing.Config{Content: tracing.ContentConfig{ModelInput: true}})
	if err != nil {
		t.Fatal(err)
	}
	got, keep := p.Capture(t.Context(), "model_input", strings.Repeat("a", 4097))
	if !keep || len(got) != 4096 {
		t.Fatalf("default field cap: keep=%v bytes=%d", keep, len(got))
	}
}
