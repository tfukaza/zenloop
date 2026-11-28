// Package oteladapter translates native Zenloop observations into OpenTelemetry.
package oteladapter

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/tfukaza/zenloop/sdk/tracing"
	"go.opentelemetry.io/contrib/bridges/otelslog"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	loggrpc "go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploggrpc"
	loghttp "go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp"
	metricgrpc "go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetricgrpc"
	metrichttp "go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	tracegrpc "go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	tracehttp "go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	logapi "go.opentelemetry.io/otel/log"
	metricapi "go.opentelemetry.io/otel/metric"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"
)

// Config describes the application service; endpoints use standard OTEL variables.
type Config struct{ ServiceName string }

// Processor owns its private OTel SDK providers and never changes globals.
type Processor struct {
	tracing.ProcessorBase
	mu     sync.Mutex
	active map[string]trace.Span
	tp     *sdktrace.TracerProvider
	lp     *sdklog.LoggerProvider
	mp     *sdkmetric.MeterProvider
	tracer trace.Tracer
	meter  metricapi.Meter
	logger logapi.Logger
}

func endpoint(signal string) bool {
	return os.Getenv("OTEL_"+signal+"_EXPORTER") != "none" && (os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") != "" || os.Getenv("OTEL_EXPORTER_OTLP_"+signal+"_ENDPOINT") != "")
}

// NewEnvironmentProcessor initializes only signals with configured destinations. No endpoint means no network traffic.
func NewEnvironmentProcessor(ctx context.Context, c Config) (p *Processor, err error) {
	p = &Processor{active: make(map[string]trace.Span)}
	defer func() {
		if err != nil {
			cleanup, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			_ = p.Shutdown(cleanup)
		}
	}()
	for _, signal := range []string{"TRACES", "LOGS", "METRICS"} {
		if endpoint(signal) {
			switch protocol(signal) {
			case "", "http/protobuf", "grpc":
			default:
				return p, fmt.Errorf("unsupported OTLP protocol")
			}
			if selector := os.Getenv("OTEL_" + signal + "_EXPORTER"); selector != "" && selector != "otlp" && selector != "none" {
				return p, fmt.Errorf("unsupported OTel exporter selector")
			}
		}
	}
	resourceOptions := []resource.Option{resource.WithAttributes(attribute.String("service.name", "zenloop")), resource.WithFromEnv(), resource.WithTelemetrySDK()}
	if c.ServiceName != "" {
		resourceOptions = append(resourceOptions, resource.WithAttributes(attribute.String("service.name", c.ServiceName)))
	}
	res, resErr := resource.New(ctx, resourceOptions...)
	if resErr != nil {
		return p, resErr
	}
	if strings.EqualFold(os.Getenv("OTEL_SDK_DISABLED"), "true") {
		return p, nil
	}
	if endpoint("TRACES") {
		var e sdktrace.SpanExporter
		var eerr error
		if protocol("TRACES") == "grpc" {
			e, eerr = tracegrpc.New(ctx)
		} else {
			e, eerr = tracehttp.New(ctx)
		}
		if eerr != nil {
			return p, eerr
		}
		p.tp = sdktrace.NewTracerProvider(sdktrace.WithResource(res), sdktrace.WithIDGenerator(nativeIDs{}), sdktrace.WithBatcher(e))
		p.tracer = p.tp.Tracer("zenloop")
	}
	if endpoint("LOGS") {
		var e sdklog.Exporter
		var eerr error
		if protocol("LOGS") == "grpc" {
			e, eerr = loggrpc.New(ctx)
		} else {
			e, eerr = loghttp.New(ctx)
		}
		if eerr != nil {
			return p, eerr
		}
		p.lp = sdklog.NewLoggerProvider(sdklog.WithResource(res), sdklog.WithProcessor(sdklog.NewBatchProcessor(e)))
		p.logger = p.lp.Logger("zenloop")
	}
	if endpoint("METRICS") {
		var e sdkmetric.Exporter
		var eerr error
		if protocol("METRICS") == "grpc" {
			e, eerr = metricgrpc.New(ctx)
		} else {
			e, eerr = metrichttp.New(ctx)
		}
		if eerr != nil {
			return p, eerr
		}
		p.mp = sdkmetric.NewMeterProvider(sdkmetric.WithResource(res), sdkmetric.WithReader(sdkmetric.NewPeriodicReader(e)))
		p.meter = p.mp.Meter("zenloop")
	}
	return p, nil
}

type idKey struct{}
type nativeIDs struct{}

func (nativeIDs) NewIDs(ctx context.Context) (trace.TraceID, trace.SpanID) {
	if value, ok := ctx.Value(idKey{}).(tracing.SpanContext); ok {
		if c := spanContext(value); c.IsValid() {
			return c.TraceID(), c.SpanID()
		}
	}
	var tid trace.TraceID
	var sid trace.SpanID
	_, _ = rand.Read(tid[:])
	_, _ = rand.Read(sid[:])
	return tid, sid
}
func (nativeIDs) NewSpanID(ctx context.Context, _ trace.TraceID) trace.SpanID {
	if value, ok := ctx.Value(idKey{}).(tracing.SpanContext); ok {
		if c := spanContext(value); c.IsValid() {
			return c.SpanID()
		}
	}
	var sid trace.SpanID
	_, _ = rand.Read(sid[:])
	return sid
}
func spanContext(c tracing.SpanContext) trace.SpanContext {
	tid, _ := trace.TraceIDFromHex(c.TraceID)
	sid, _ := trace.SpanIDFromHex(c.SpanID)
	return trace.NewSpanContext(trace.SpanContextConfig{TraceID: tid, SpanID: sid, TraceFlags: trace.TraceFlags(c.Flags)})
}

// Parent imports ambient OTel identity into native parentage.
func (p *Processor) Parent(ctx context.Context) tracing.SpanContext {
	c := trace.SpanContextFromContext(ctx)
	if !c.IsValid() {
		return tracing.SpanContext{}
	}
	return tracing.SpanContext{TraceID: c.TraceID().String(), SpanID: c.SpanID().String(), Flags: byte(c.TraceFlags())}
}
func attrs(values map[string]string) []attribute.KeyValue {
	a := make([]attribute.KeyValue, 0, len(values))
	for k, v := range values {
		a = append(a, attribute.String(k, v))
	}
	return a
}

// OnSpanStart updates metrics after the context bridge has established the span.
func (p *Processor) OnSpanStart(ctx context.Context, s tracing.SpanSnapshot) {
	if p.meter != nil {
		active, _ := p.meter.Int64UpDownCounter("zenloop." + s.Kind + ".active")
		active.Add(ctx, 1)
	}

}

// Bind creates the SDK span before native notifications and nested instrumentation.
func (p *Processor) Bind(ctx context.Context, s tracing.SpanSnapshot) context.Context {
	if p.tracer == nil {
		return trace.ContextWithSpanContext(ctx, spanContext(s.Context))
	}
	parentCtx := trace.ContextWithSpanContext(ctx, spanContext(s.Parent))
	parentCtx = context.WithValue(parentCtx, idKey{}, s.Context)
	bound, span := p.tracer.Start(parentCtx, s.Name, trace.WithTimestamp(s.StartedAt), trace.WithAttributes(attrs(s.Operation.Attributes)...))
	p.mu.Lock()
	p.active[s.Context.SpanID] = span
	p.mu.Unlock()
	return context.WithValue(bound, idKey{}, tracing.SpanContext{})
}

// OnSpanEnd records terminal attributes and aggregates measurements before batching.
func (p *Processor) OnSpanEnd(ctx context.Context, s tracing.SpanSnapshot) {
	p.mu.Lock()
	span := p.active[s.Context.SpanID]
	delete(p.active, s.Context.SpanID)
	p.mu.Unlock()
	if span != nil {
		span.SetAttributes(attribute.String("outcome", s.Outcome))
		span.SetAttributes(attrs(s.Result.Attributes)...)
		if s.Outcome != "success" {
			span.SetStatus(codes.Error, s.Outcome)
		}
		span.End(trace.WithTimestamp(s.EndedAt))
	}
	if p.meter != nil {
		labels := []attribute.KeyValue{attribute.String("outcome", s.Outcome)}
		for _, key := range []string{"tool", "model", "provider", "client", "purpose"} {
			if value := s.Operation.Attributes[key]; value != "" {
				labels = append(labels, attribute.String(key, value))
			}
		}
		options := metricapi.WithAttributes(labels...)
		active, _ := p.meter.Int64UpDownCounter("zenloop." + s.Kind + ".active")
		active.Add(ctx, -1)
		metricName := "zenloop." + s.Kind + ".calls"
		if s.Kind == "tool" && s.Result.Attributes["invoked"] == "false" {
			metricName = "zenloop.tool.rejections"
		}
		count, _ := p.meter.Int64Counter(metricName)
		count.Add(ctx, 1, options)
		duration, _ := p.meter.Float64Histogram("zenloop."+s.Kind+".duration", metricapi.WithUnit("s"))
		duration.Record(ctx, s.Duration.Seconds(), options)
		for name, value := range s.Measurements {
			p.measure(ctx, name, value, labels)
		}
	}
	logAttributes := map[string]string{}
	for k, v := range s.Operation.Attributes {
		logAttributes[k] = v
	}
	for k, v := range s.Result.Attributes {
		logAttributes[k] = v
	}
	logAttributes["outcome"] = s.Outcome
	p.OnEvent(ctx, tracing.Event{Kind: s.Kind + ".completed", Time: s.EndedAt, Context: s.Context, Attributes: logAttributes, Measurements: s.Measurements})
}

// OnEvent emits metadata-only structured diagnostics.
func (p *Processor) OnEvent(ctx context.Context, e tracing.Event) {
	if p.meter != nil && (e.Kind == tracing.EventToolQueued || e.Kind == tracing.EventTaskChildWait) {
		for name, value := range e.Measurements {
			if strings.HasSuffix(name, ".duration") {
				p.measure(ctx, name, value, nil)
			}
		}
	}
	if p.meter != nil && (e.Kind == tracing.EventModelRejected || e.Kind == "tool.rejected") {
		name := "zenloop.model.rejections"
		if e.Kind == "tool.rejected" {
			name = "zenloop.tool.rejections"
		}
		counter, err := p.meter.Int64Counter(name)
		if err == nil {
			counter.Add(ctx, 1)
		}
	}
	if p.logger == nil {
		return
	}
	ctx = trace.ContextWithSpanContext(ctx, spanContext(e.Context))
	var r logapi.Record
	r.SetTimestamp(e.Time)
	r.SetEventName(e.Kind)
	r.SetSeverity(logapi.SeverityInfo)
	if strings.HasSuffix(e.Kind, "_start") {
		r.SetSeverity(logapi.SeverityDebug)
	} else if e.Attributes["outcome"] == "error" || e.Attributes["outcome"] == "timeout" {
		r.SetSeverity(logapi.SeverityError)
	}
	r.SetBody(attribute.StringValue(e.Kind))
	for k, v := range e.Attributes {
		r.AddAttributes(attribute.String(k, v))
	}
	for k, v := range e.Measurements {
		r.AddAttributes(attribute.Float64(k, v))
	}
	p.logger.Emit(ctx, r)
}

// LogHandler exports ordinary slog diagnostics through this private logging provider.
func (p *Processor) LogHandler() slog.Handler {
	if p.lp == nil {
		return slog.DiscardHandler
	}
	return otelslog.NewHandler("zenloop", otelslog.WithLoggerProvider(p.lp))
}

// ForceFlush drains completed records without ending active spans.
func (p *Processor) ForceFlush(ctx context.Context) error {
	var err error
	if p.tp != nil {
		err = errors.Join(err, p.tp.ForceFlush(ctx))
	}
	if p.lp != nil {
		err = errors.Join(err, p.lp.ForceFlush(ctx))
	}
	if p.mp != nil {
		err = errors.Join(err, p.mp.ForceFlush(ctx))
	}
	return err
}

// Shutdown releases providers after their borrowing sessions have closed.
func (p *Processor) Shutdown(ctx context.Context) error {
	var err error
	if p.tp != nil {
		err = errors.Join(err, p.tp.Shutdown(ctx))
	}
	if p.lp != nil {
		err = errors.Join(err, p.lp.Shutdown(ctx))
	}
	if p.mp != nil {
		err = errors.Join(err, p.mp.Shutdown(ctx))
	}
	return err
}

// Inject carries only validated W3C traceparent, never baggage or authentication.
func Inject(ctx context.Context) string {
	c := tracing.Context(ctx)
	if !spanContext(c).IsValid() {
		return ""
	}
	return "00-" + c.TraceID + "-" + c.SpanID + "-" + hex.EncodeToString([]byte{c.Flags})
}

func protocol(signal string) string {
	if v := os.Getenv("OTEL_EXPORTER_OTLP_" + signal + "_PROTOCOL"); v != "" {
		return v
	}
	return os.Getenv("OTEL_EXPORTER_OTLP_PROTOCOL")
}

func (p *Processor) measure(ctx context.Context, name string, value float64, labels []attribute.KeyValue) {
	if p.meter == nil {
		return
	}
	if strings.HasSuffix(name, ".duration") || strings.HasSuffix(name, "_bytes") || strings.HasPrefix(name, "compaction.") && name != "compaction.token_reduction" {
		unit := "s"
		if strings.HasSuffix(name, "_bytes") {
			unit = "By"
		} else if strings.Contains(name, "tokens") {
			unit = "{token}"
		}
		hist, err := p.meter.Float64Histogram("zenloop."+name, metricapi.WithUnit(unit))
		if err == nil {
			hist.Record(ctx, value, metricapi.WithAttributes(labels...))
		}
		return
	}
	if value >= 0 {
		counter, err := p.meter.Float64Counter("zenloop." + name)
		if err == nil {
			counter.Add(ctx, value, metricapi.WithAttributes(labels...))
		}
	}
}
