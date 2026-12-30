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
	"unicode/utf8"

	"github.com/tfukaza/zenloop/sdk/tracing"
)

func TestContentCaptureDisabledByDefault(t *testing.T) {
	calls := 0
	provider, err := tracing.NewProvider(tracing.Config{Content: tracing.ContentConfig{Filter: func(context.Context, tracing.Content) (string, bool) { calls++; return "unexpected", true }}})
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"model_input", "model_output", "tool_arguments", "tool_results", "error", "native_replay", "headers", "credentials"} {
		if provider.Captures(kind) {
			t.Errorf("default captures %s", kind)
		}
		if text, keep := provider.Capture(t.Context(), kind, "private-content"); keep || text != "" {
			t.Errorf("default %s capture=(%q,%v)", kind, text, keep)
		}
	}
	if calls != 0 {
		t.Fatalf("disabled capture called filter %d times", calls)
	}
	var disabled *tracing.Provider
	if text, keep := disabled.Capture(t.Context(), "model_input", "private-content"); keep || text != "" {
		t.Fatal("nil provider captured content")
	}
}

func TestContentFilterRunsBeforeTruncation(t *testing.T) {
	type key struct{}
	ctx := context.WithValue(t.Context(), key{}, "retained-context")
	original := strings.Repeat("a", 5000) + "secret-after-limit"
	calls := 0
	provider, err := tracing.NewProvider(tracing.Config{Content: tracing.ContentConfig{ModelInput: true, MaxBytesPerField: 8, Filter: func(c context.Context, content tracing.Content) (string, bool) {
		calls++
		if c.Value(key{}) != "retained-context" || content.Kind != "model_input" || content.Text != original {
			t.Errorf("filter did not receive full original content and context: kind=%s bytes=%d", content.Kind, len(content.Text))
		}
		return "redacted-long", true
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if text, keep := provider.Capture(ctx, "model_input", original); !keep || text != "redacted" {
		t.Errorf("filtered capture=(%q,%v)", text, keep)
	}
	if calls != 1 {
		t.Fatalf("filter calls=%d", calls)
	}
}

func TestContentFilterRejectionAndPanicDiscardContent(t *testing.T) {
	for _, panicFilter := range []bool{false, true} {
		name := "reject"
		if panicFilter {
			name = "panic"
		}
		t.Run(name, func(t *testing.T) {
			p, err := tracing.NewProvider(tracing.Config{Content: tracing.ContentConfig{Errors: true, Filter: func(context.Context, tracing.Content) (string, bool) {
				if panicFilter {
					panic("private-panic")
				}
				return "private-rejected-result", false
			}}})
			if err != nil {
				t.Fatal(err)
			}
			if text, keep := p.Capture(t.Context(), "error", "private-error"); keep || text != "" {
				t.Errorf("rejected content escaped=(%q,%v)", text, keep)
			}
		})
	}
}

func TestContentFieldCapPreservesUTF8(t *testing.T) {
	p, err := tracing.NewProvider(tracing.Config{Content: tracing.ContentConfig{ToolResults: true}})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, text, want string }{
		{"below", strings.Repeat("a", 4095), strings.Repeat("a", 4095)},
		{"exact", strings.Repeat("a", 4096), strings.Repeat("a", 4096)},
		{"above", strings.Repeat("a", 4097), strings.Repeat("a", 4096)},
		{"split rune", strings.Repeat("a", 4095) + "界", strings.Repeat("a", 4095)},
		{"whole runes", strings.Repeat("界", 1366), strings.Repeat("界", 1365)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text, keep := p.Capture(t.Context(), "tool_results", tc.text)
			if !keep || text != tc.want || !utf8.ValidString(text) {
				t.Errorf("capture keep=%v bytes=%d valid=%v wantbytes=%d", keep, len(text), utf8.ValidString(text), len(tc.want))
			}
		})
	}
}

func TestContentRecordBudgetSpansAndEvents(t *testing.T) {
	for _, tc := range []struct {
		name          string
		field, record int
	}{{"defaults", 4096, 16384}, {"configured", 8, 10}} {
		t.Run(tc.name, func(t *testing.T) {
			var starts, ends []tracing.SpanSnapshot
			var events []tracing.Event
			observer := &callbacks{start: func(_ context.Context, s tracing.SpanSnapshot) { starts = append(starts, s) }, end: func(_ context.Context, s tracing.SpanSnapshot) { ends = append(ends, s) }, event: func(_ context.Context, e tracing.Event) { events = append(events, e) }}
			limits := tracing.ContentConfig{ModelInput: true, ModelOutput: true}
			if tc.name == "configured" {
				limits.MaxBytesPerField = tc.field
				limits.MaxBytesPerRecord = tc.record
			}
			p, err := tracing.NewProvider(tracing.Config{Content: limits, Processors: []tracing.Processor{observer}})
			if err != nil {
				t.Fatal(err)
			}
			input, keep := p.Capture(t.Context(), "model_input", strings.Repeat("a", tc.field+1))
			if !keep {
				t.Fatal("input capture disabled")
			}
			output, keep := p.Capture(t.Context(), "model_output", strings.Repeat("b", tc.field+1))
			if !keep {
				t.Fatal("output capture disabled")
			}
			operation := map[string]string{"content.input_a": input, "content.input_b": input, "metadata": "retained"}
			result := map[string]string{"content.output_a": output, "content.output_b": output, "content.output_c": output, "metadata": "retained"}
			ctx, span := p.StartSpan(t.Context(), tracing.Operation{Attributes: operation})
			span.End(tracing.Result{Attributes: result})
			p.Emit(ctx, tracing.Event{Attributes: map[string]string{"content.a": input, "content.b": input, "content.c": output, "content.d": output, "content.e": output, "metadata": "retained"}})
			total := func(maps ...map[string]string) int {
				t.Helper()
				n := 0
				for _, attributes := range maps {
					if attributes["metadata"] != "retained" {
						t.Error("content budget removed safe metadata")
					}
					for key, text := range attributes {
						if strings.HasPrefix(key, "content.") {
							if len(text) > tc.field || !utf8.ValidString(text) {
								t.Errorf("invalid bounded field %s bytes=%d", key, len(text))
							}
							n += len(text)
						}
					}
				}
				return n
			}
			if len(starts) != 1 || len(ends) != 1 || len(events) != 1 {
				t.Fatalf("callbacks starts=%d ends=%d events=%d", len(starts), len(ends), len(events))
			}
			if n := total(starts[0].Operation.Attributes); n > tc.record {
				t.Errorf("start content bytes=%d limit=%d", n, tc.record)
			}
			if n := total(ends[0].Operation.Attributes, ends[0].Result.Attributes); n != tc.record {
				t.Errorf("end content bytes=%d want bounded budget=%d", n, tc.record)
			}
			if n := total(events[0].Attributes); n != tc.record {
				t.Errorf("event content bytes=%d want bounded budget=%d", n, tc.record)
			}
			if operation["content.input_a"] != input || result["content.output_c"] != output {
				t.Error("budget mutated caller attributes")
			}
		})
	}
}

func TestContentRecordBudgetDoesNotSplitRune(t *testing.T) {
	var ended tracing.SpanSnapshot
	observer := &callbacks{end: func(_ context.Context, s tracing.SpanSnapshot) { ended = s }}
	p, err := tracing.NewProvider(tracing.Config{Content: tracing.ContentConfig{ModelInput: true, ModelOutput: true, MaxBytesPerField: 6, MaxBytesPerRecord: 7}, Processors: []tracing.Processor{observer}})
	if err != nil {
		t.Fatal(err)
	}
	input, _ := p.Capture(t.Context(), "model_input", "界界界")
	output, _ := p.Capture(t.Context(), "model_output", "界界界")
	_, span := p.StartSpan(t.Context(), tracing.Operation{Attributes: map[string]string{"content.input": input}})
	span.End(tracing.Result{Attributes: map[string]string{"content.output": output}})
	if ended.Operation.Attributes["content.input"] != "界界" || ended.Result.Attributes["content.output"] != "" {
		t.Errorf("record budget split or overran rune: %+v", ended)
	}
}

func TestCaptureNormalizesInvalidUTF8BeforeBudget(t *testing.T) {
	p, err := tracing.NewProvider(tracing.Config{Content: tracing.ContentConfig{ToolArguments: true, MaxBytesPerField: 3}})
	if err != nil {
		t.Fatal(err)
	}
	for _, input := range []string{"ab\xff\xff", "\xff", "a\xffb"} {
		value, ok := p.Capture(t.Context(), "tool_arguments", input)
		if !ok || !utf8.ValidString(value) || len(value) > 3 {
			t.Fatalf("invalid bounded content %q", value)
		}
	}
}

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

func TestTraceparentValidationAndUnsampledRoundTrip(t *testing.T) {
	const valid = "00-11111111111111111111111111111111-2222222222222222-00"
	type key struct{}
	original, cancel := context.WithCancel(context.WithValue(t.Context(), key{}, "retained"))
	defer cancel()
	extracted := tracing.ExtractTraceparent(original, valid)
	expected := tracing.SpanContext{TraceID: strings.Repeat("1", 32), SpanID: strings.Repeat("2", 16)}
	if got := tracing.Context(extracted); got != expected {
		t.Fatalf("unsampled context=%#v", got)
	}
	if got := tracing.Traceparent(extracted); got != valid {
		t.Fatalf("round trip=%q", got)
	}
	if extracted.Value(key{}) != "retained" {
		t.Fatal("lost context values")
	}
	cancel()
	if extracted.Err() != context.Canceled {
		t.Fatal("lost context cancellation")
	}
	for _, value := range []string{
		"00-" + strings.Repeat("0", 32) + "-2222222222222222-00",
		"00-11111111111111111111111111111111-0000000000000000-00",
		"00-" + strings.Repeat("g", 32) + "-2222222222222222-00",
		"00-" + strings.Repeat("A", 32) + "-2222222222222222-00",
		"00-11111111111111111111111111111111-2222222222222222-FF",
		"00-11111111111111111111111111111111-2222222222222222-xx",
		"01-11111111111111111111111111111111-2222222222222222-00",
		valid + "-extra",
	} {
		if got := tracing.ExtractTraceparent(extracted, value); got != extracted {
			t.Errorf("accepted malformed traceparent %q", value)
		}
	}
	for _, identity := range []tracing.SpanContext{
		{TraceID: strings.Repeat("g", 32), SpanID: strings.Repeat("2", 16)},
		{TraceID: strings.Repeat("0", 32), SpanID: strings.Repeat("2", 16)},
		{TraceID: strings.Repeat("1", 32), SpanID: strings.Repeat("0", 16)},
		{TraceID: strings.Repeat("A", 32), SpanID: strings.Repeat("2", 16)},
		{TraceID: strings.Repeat("1", 32)},
	} {
		if got := tracing.Traceparent(tracing.WithContext(original, identity)); got != "" {
			t.Errorf("exported malformed identity %#v: %q", identity, got)
		}
	}
}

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
