package oteladapter_test

import (
	"context"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/tracing"
	"github.com/tfukaza/zenloop/sdk/tracing/oteladapter"
	"go.opentelemetry.io/otel/trace"
	logcollect "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	metriccollect "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	tracecollect "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	logpb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricpb "go.opentelemetry.io/proto/otlp/metrics/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"
)

// wireCollector exercises the exporters' actual HTTP/protobuf boundary, without
// sharing adapter conversion helpers or requiring an external collector.
type wireCollector struct {
	mu      sync.Mutex
	spans   []*tracepb.Span
	logs    []*logpb.LogRecord
	metrics map[string]*metricpb.Metric
	errors  []error
}

func (c *wireCollector) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	data, err := io.ReadAll(r.Body)
	c.mu.Lock()
	defer c.mu.Unlock()
	if err == nil {
		switch r.URL.Path {
		case "/v1/traces":
			var request tracecollect.ExportTraceServiceRequest
			err = proto.Unmarshal(data, &request)
			for _, resource := range request.ResourceSpans {
				for _, scope := range resource.ScopeSpans {
					c.spans = append(c.spans, scope.Spans...)
				}
			}
		case "/v1/logs":
			var request logcollect.ExportLogsServiceRequest
			err = proto.Unmarshal(data, &request)
			for _, resource := range request.ResourceLogs {
				for _, scope := range resource.ScopeLogs {
					c.logs = append(c.logs, scope.LogRecords...)
				}
			}
		case "/v1/metrics":
			var request metriccollect.ExportMetricsServiceRequest
			err = proto.Unmarshal(data, &request)
			for _, resource := range request.ResourceMetrics {
				for _, scope := range resource.ScopeMetrics {
					for _, metric := range scope.Metrics {
						c.metrics[metric.Name] = metric
					}
				}
			}
		default:
			http.NotFound(w, r)
			return
		}
	}
	if err != nil {
		c.errors = append(c.errors, err)
		http.Error(w, "invalid protobuf", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/x-protobuf")
	w.WriteHeader(http.StatusOK)
}

func newWireProvider(t *testing.T, sampler string, extra ...tracing.Processor) (*tracing.Provider, *wireCollector) {
	t.Helper()
	collector := &wireCollector{metrics: make(map[string]*metricpb.Metric)}
	server := httptest.NewServer(collector)
	t.Cleanup(server.Close)
	for _, entry := range os.Environ() {
		if name, _, _ := strings.Cut(entry, "="); strings.HasPrefix(name, "OTEL_") {
			t.Setenv(name, "")
		}
	}
	for _, signal := range []string{"TRACES", "LOGS", "METRICS"} {
		t.Setenv("OTEL_EXPORTER_OTLP_"+signal+"_ENDPOINT", server.URL+"/v1/"+map[string]string{"TRACES": "traces", "LOGS": "logs", "METRICS": "metrics"}[signal])
		t.Setenv("OTEL_EXPORTER_OTLP_"+signal+"_HEADERS", "")
		t.Setenv("OTEL_EXPORTER_OTLP_"+signal+"_COMPRESSION", "none")
	}
	t.Setenv("OTEL_SDK_DISABLED", "false")
	t.Setenv("OTEL_EXPORTER_OTLP_HEADERS", "")
	t.Setenv("OTEL_TRACES_SAMPLER", sampler)
	t.Setenv("OTEL_METRIC_EXPORT_INTERVAL", "600000")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	processor, err := oteladapter.NewEnvironmentProcessor(ctx, oteladapter.Config{ServiceName: "wire-test"})
	if err != nil {
		t.Fatal(err)
	}
	provider, err := tracing.NewProvider(tracing.Config{Processors: append([]tracing.Processor{processor}, extra...)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 3*time.Second)
		defer stop()
		if err := provider.Shutdown(cleanup); err != nil {
			t.Error(err)
		}
	})
	return provider, collector
}

func TestHTTPExportPreservesNativeIdentityContextAndMeasurements(t *testing.T) {
	provider, collector := newWireProvider(t, "always_on")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	parentTrace, err := trace.TraceIDFromHex("11111111111111111111111111111111")
	if err != nil {
		t.Fatal(err)
	}
	parentSpan, err := trace.SpanIDFromHex("2222222222222222")
	if err != nil {
		t.Fatal(err)
	}
	external := trace.NewSpanContext(trace.SpanContextConfig{TraceID: parentTrace, SpanID: parentSpan, TraceFlags: trace.FlagsSampled, Remote: true})
	type valueKey struct{}
	base := context.WithValue(trace.ContextWithRemoteSpanContext(ctx, external), valueKey{}, "retained")
	base, cancelSpan := context.WithCancel(base)
	defer cancelSpan()
	active, span := provider.StartSpan(base, tracing.Operation{Name: "model-wire", Kind: "model"})
	native := tracing.Context(active)
	otel := trace.SpanContextFromContext(active)
	if native.TraceID != parentTrace.String() || native.SpanID == "" || native.SpanID == parentSpan.String() {
		t.Fatalf("invalid native child: %+v", native)
	}
	if otel.TraceID().String() != native.TraceID || otel.SpanID().String() != native.SpanID {
		t.Fatalf("active OTel=%v native=%+v", otel, native)
	}
	if active.Value(valueKey{}) != "retained" {
		t.Fatal("Bind discarded context values")
	}
	deadline, ok := active.Deadline()
	wantDeadline, _ := base.Deadline()
	if !ok || !deadline.Equal(wantDeadline) {
		t.Fatal("Bind discarded deadline")
	}
	cancelSpan()
	if active.Err() != context.Canceled {
		t.Fatal("Bind discarded cancellation")
	}
	provider.Emit(active, tracing.Event{Kind: "usage", Measurements: map[string]float64{"input": 7, "output": 3}})
	// Flush must export events but must not complete a live span.
	if err := provider.ForceFlush(ctx); err != nil {
		t.Fatal(err)
	}
	collector.mu.Lock()
	premature := len(collector.spans)
	collector.mu.Unlock()
	if premature != 0 {
		t.Fatalf("ForceFlush ended %d active spans", premature)
	}
	span.End(tracing.Result{Outcome: "success", Measurements: map[string]float64{"model.input_tokens": 7, "model.output_tokens": 3, "model.total_tokens": 10}})
	if err := provider.ForceFlush(ctx); err != nil {
		t.Fatal(err)
	}
	collector.mu.Lock()
	defer collector.mu.Unlock()
	if len(collector.errors) != 0 {
		t.Fatalf("collector errors: %v", collector.errors)
	}
	if len(collector.spans) != 1 {
		t.Fatalf("exported spans=%d", len(collector.spans))
	}
	exported := collector.spans[0]
	if hex.EncodeToString(exported.TraceId) != native.TraceID || hex.EncodeToString(exported.SpanId) != native.SpanID || hex.EncodeToString(exported.ParentSpanId) != parentSpan.String() {
		t.Fatalf("wire identity differs from native: %v", exported)
	}
	if exported.Name != "model-wire" || exported.EndTimeUnixNano < exported.StartTimeUnixNano {
		t.Fatalf("wrong span lifecycle: %v", exported)
	}
	foundUsage := false
	for _, record := range collector.logs {
		if record.EventName != "usage" {
			continue
		}
		if foundUsage {
			t.Fatal("duplicate usage event")
		}
		foundUsage = true
		if hex.EncodeToString(record.TraceId) != native.TraceID || hex.EncodeToString(record.SpanId) != native.SpanID {
			t.Fatalf("log identity differs from native: %v", record)
		}
		values := make(map[string]float64)
		for _, attr := range record.Attributes {
			values[attr.Key] = attr.Value.GetDoubleValue()
		}
		if values["input"] != 7 || values["output"] != 3 {
			t.Errorf("usage log measurements=%v", values)
		}
	}
	if !foundUsage {
		t.Fatal("usage event not exported as correlated log")
	}
	for name, want := range map[string]float64{"zenloop.model.input_tokens": 7, "zenloop.model.output_tokens": 3, "zenloop.model.total_tokens": 10, "zenloop.model.calls": 1} {
		metric := collector.metrics[name]
		if metric == nil {
			t.Errorf("missing metric %s", name)
			continue
		}
		sum := metric.GetSum()
		if sum == nil || !sum.IsMonotonic || len(sum.DataPoints) != 1 {
			t.Errorf("metric %s not a single counter: %v", name, metric)
			continue
		}
		point := sum.DataPoints[0]
		got := point.GetAsDouble()
		if _, ok := point.Value.(*metricpb.NumberDataPoint_AsInt); ok {
			got = float64(point.GetAsInt())
		}
		if got != want {
			t.Errorf("metric %s=%v want %v", name, got, want)
		}
	}
	duration := collector.metrics["zenloop.model.duration"]
	if duration == nil || duration.Unit != "s" || len(duration.GetHistogram().GetDataPoints()) != 1 || duration.GetHistogram().DataPoints[0].Count != 1 {
		t.Errorf("missing one duration observation in seconds: %v", duration)
	}
}

type nativeCompletion struct {
	tracing.ProcessorBase
	start, span            tracing.SpanSnapshot
	startNative, endNative tracing.SpanContext
	startOTel, endOTel     trace.SpanContext
}

func (r *nativeCompletion) OnSpanStart(ctx context.Context, s tracing.SpanSnapshot) {
	r.start = s
	r.startNative = tracing.Context(ctx)
	r.startOTel = trace.SpanContextFromContext(ctx)
}
func (r *nativeCompletion) OnSpanEnd(ctx context.Context, s tracing.SpanSnapshot) {
	r.span = s
	r.endNative = tracing.Context(ctx)
	r.endOTel = trace.SpanContextFromContext(ctx)
}

func TestDroppedOTelSpanPropagatesUnsampledNativeContext(t *testing.T) {
	completion := new(nativeCompletion)
	provider, collector := newWireProvider(t, "always_off", completion)
	ctx, span := provider.StartSpan(t.Context(), tracing.Operation{Name: "dropped-model", Kind: "model"})
	native := tracing.Context(ctx)
	active := trace.SpanContextFromContext(ctx)
	if native.TraceID != active.TraceID().String() || native.SpanID != active.SpanID().String() {
		t.Fatal("sampler changed native IDs")
	}
	if native.Flags != 0 || active.IsSampled() {
		t.Errorf("dropped span sampled native=%+v active=%v", native, active)
	}
	want := "00-" + native.TraceID + "-" + native.SpanID + "-00"
	if got := tracing.Traceparent(ctx); got != want {
		t.Errorf("native traceparent=%q want %q", got, want)
	}
	provider.Emit(ctx, tracing.Event{Kind: "unsampled-event"})
	span.End(tracing.Result{Outcome: "success", Measurements: map[string]float64{"model.input_tokens": 7}})
	if completion.start.Context != native || completion.span.Context != native {
		t.Errorf("lifecycle context changed: start=%+v end=%+v active=%+v", completion.start.Context, completion.span.Context, native)
	}
	if completion.startNative != native || completion.endNative != native || !completion.startOTel.Equal(active) || !completion.endOTel.Equal(active) {
		t.Errorf("observer context differs from active span: start native=%+v OTel=%v end native=%+v OTel=%v", completion.startNative, completion.startOTel, completion.endNative, completion.endOTel)
	}
	flush, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := provider.ForceFlush(flush); err != nil {
		t.Fatal(err)
	}
	collector.mu.Lock()
	defer collector.mu.Unlock()
	if len(collector.errors) != 0 {
		t.Fatalf("collector errors=%v", collector.errors)
	}
	if len(collector.spans) != 0 {
		t.Errorf("always_off exported %d trace spans", len(collector.spans))
	}
	found := false
	for _, record := range collector.logs {
		if record.EventName == "unsampled-event" {
			found = true
			if hex.EncodeToString(record.TraceId) != native.TraceID || hex.EncodeToString(record.SpanId) != native.SpanID {
				t.Error("unsampled log lost correlation")
			}
		}
	}
	if !found {
		t.Error("trace sampling suppressed independent log")
	}
	metric := collector.metrics["zenloop.model.input_tokens"]
	if metric == nil || len(metric.GetSum().GetDataPoints()) != 1 || metric.GetSum().DataPoints[0].GetAsDouble() != 7 {
		t.Errorf("trace sampling suppressed token metric: %v", metric)
	}
}

func TestApplicationOTelChildUsesDistinctIDUnderNativeSpan(t *testing.T) {
	provider, collector := newWireProvider(t, "always_on")
	ctx, nativeSpan := provider.StartSpan(t.Context(), tracing.Operation{Name: "native-parent", Kind: "model"})
	native := tracing.Context(ctx)
	tracer := trace.SpanFromContext(ctx).TracerProvider().Tracer("application")
	_, child := tracer.Start(ctx, "application-child")
	childContext := child.SpanContext()
	if !childContext.IsValid() || childContext.TraceID().String() != native.TraceID || childContext.SpanID().String() == native.SpanID {
		t.Errorf("application child did not get distinct valid identity: native=%+v child=%v", native, childContext)
	}
	child.End()
	nativeSpan.End(tracing.Result{Outcome: "success"})
	flush, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := provider.ForceFlush(flush); err != nil {
		t.Fatal(err)
	}
	collector.mu.Lock()
	defer collector.mu.Unlock()
	if len(collector.errors) != 0 {
		t.Fatalf("collector errors=%v", collector.errors)
	}
	if len(collector.spans) != 2 {
		t.Fatalf("exported spans=%d want2", len(collector.spans))
	}
	var foundParent, foundChild bool
	for _, span := range collector.spans {
		switch span.Name {
		case "native-parent":
			foundParent = true
			if hex.EncodeToString(span.TraceId) != native.TraceID || hex.EncodeToString(span.SpanId) != native.SpanID {
				t.Errorf("native export lost native identity: %v", span)
			}
		case "application-child":
			foundChild = true
			if hex.EncodeToString(span.TraceId) != native.TraceID || hex.EncodeToString(span.SpanId) != childContext.SpanID().String() || hex.EncodeToString(span.ParentSpanId) != native.SpanID {
				t.Errorf("application child wire ancestry=%v", span)
			}
		}
	}
	if !foundParent || !foundChild {
		t.Errorf("missing parent/child exports: parent=%v child=%v", foundParent, foundChild)
	}
}

func TestApplicationOTelRootsWithoutNativeOverrideGetValidUniqueIDs(t *testing.T) {
	provider, collector := newWireProvider(t, "always_on")
	ctx, native := provider.StartSpan(t.Context(), tracing.Operation{Name: "native", Kind: "model"})
	tracer := trace.SpanFromContext(ctx).TracerProvider().Tracer("application")
	// An application's ordinary root context carries no private native override.
	_, first := tracer.Start(t.Context(), "application-root-one")
	_, second := tracer.Start(t.Context(), "application-root-two")
	a, b := first.SpanContext(), second.SpanContext()
	if !a.IsValid() || !b.IsValid() || a.TraceID() == b.TraceID() || a.SpanID() == b.SpanID() {
		t.Errorf("application roots need valid independent identities: first=%v second=%v", a, b)
	}
	first.End()
	second.End()
	native.End(tracing.Result{Outcome: "success"})
	flush, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := provider.ForceFlush(flush); err != nil {
		t.Fatal(err)
	}
	collector.mu.Lock()
	defer collector.mu.Unlock()
	found := 0
	for _, span := range collector.spans {
		var want trace.SpanContext
		switch span.Name {
		case "application-root-one":
			want = a
		case "application-root-two":
			want = b
		default:
			continue
		}
		found++
		if len(span.ParentSpanId) != 0 || hex.EncodeToString(span.TraceId) != want.TraceID().String() || hex.EncodeToString(span.SpanId) != want.SpanID().String() {
			t.Errorf("ordinary root wire identity=%v", span)
		}
	}
	if len(collector.errors) != 0 || found != 2 {
		t.Errorf("ordinary root exports=%d collector errors=%v", found, collector.errors)
	}
}

func TestLogsNameCompletionsAndGradeNativeStartEvents(t *testing.T) {
	provider, collector := newWireProvider(t, "always_on")
	ctx, span := provider.StartSpan(t.Context(), tracing.Operation{Name: "summary", Kind: tracing.KindModel})
	provider.Emit(ctx, tracing.Event{Kind: tracing.EventModelStart})
	provider.Emit(ctx, tracing.Event{Kind: "application_start"})
	span.End(tracing.Result{Outcome: tracing.OutcomeTimeout})
	flush, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := provider.ForceFlush(flush); err != nil {
		t.Fatal(err)
	}
	collector.mu.Lock()
	defer collector.mu.Unlock()
	if len(collector.errors) != 0 {
		t.Fatalf("collector errors=%v", collector.errors)
	}
	severities := make(map[string]logpb.SeverityNumber)
	for _, record := range collector.logs {
		severities[record.EventName] = record.SeverityNumber
	}
	want := map[string]logpb.SeverityNumber{
		"model_start":       logpb.SeverityNumber_SEVERITY_NUMBER_DEBUG,
		"application_start": logpb.SeverityNumber_SEVERITY_NUMBER_INFO,
		"model.completed":   logpb.SeverityNumber_SEVERITY_NUMBER_ERROR,
	}
	if !reflect.DeepEqual(severities, want) {
		t.Errorf("log severities=%v want %v", severities, want)
	}
}

func TestRejectionsAreCountedApartFromCalls(t *testing.T) {
	provider, collector := newWireProvider(t, "always_on")
	provider.Emit(t.Context(), tracing.Event{Kind: tracing.EventModelRejected})
	provider.Emit(t.Context(), tracing.Event{Kind: tracing.EventToolRejected})
	_, span := provider.StartSpan(t.Context(), tracing.Operation{Name: "lookup", Kind: tracing.KindTool})
	span.End(tracing.Result{Outcome: tracing.OutcomeError, Attributes: map[string]string{"invoked": "false"}})
	flush, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := provider.ForceFlush(flush); err != nil {
		t.Fatal(err)
	}
	collector.mu.Lock()
	defer collector.mu.Unlock()
	if len(collector.errors) != 0 {
		t.Fatalf("collector errors=%v", collector.errors)
	}
	for name, want := range map[string]int64{"zenloop.model.rejections": 1, "zenloop.tool.rejections": 2} {
		var got int64
		for _, point := range collector.metrics[name].GetSum().GetDataPoints() {
			got += point.GetAsInt()
		}
		if got != want {
			t.Errorf("metric %s=%d want %d", name, got, want)
		}
	}
	if calls := collector.metrics["zenloop.tool.calls"]; calls != nil {
		t.Errorf("rejected tool counted as a call: %v", calls)
	}
}
