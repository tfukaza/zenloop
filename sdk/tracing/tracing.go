// Package tracing defines ZenLoop-native execution records independent of exporters.
package tracing

import (
	"context"
	"time"
)

// SpanContext identifies an operation independently of its cancellation lifetime.
type SpanContext struct {
	TraceID string `json:"trace_id"`
	SpanID  string `json:"span_id"`
	Flags   byte   `json:"flags"`
}

// Operation describes the operation being started. Attributes contain metadata only.
type Operation struct {
	Name       string            `json:"name"`
	Kind       string            `json:"kind"`
	Attributes map[string]string `json:"attributes,omitempty"`
}

// Result contains the terminal classification and nonadditive measurements.
type Result struct {
	Outcome      string             `json:"outcome"`
	Attributes   map[string]string  `json:"result_attributes,omitempty"`
	Measurements map[string]float64 `json:"measurements,omitempty"`
}

// SpanSnapshot is an independently owned observation of one operation.
type SpanSnapshot struct {
	Operation `json:"operation"`
	Context   SpanContext   `json:"context"`
	Parent    SpanContext   `json:"parent"`
	StartedAt time.Time     `json:"started_at"`
	EndedAt   time.Time     `json:"ended_at,omitempty"`
	Duration  time.Duration `json:"duration_ns"`
	Result    `json:"result"`
}

// TraceSnapshot describes a session trace.
type TraceSnapshot struct {
	ID        string    `json:"trace_id"`
	Name      string    `json:"name"`
	StartedAt time.Time `json:"started_at"`
	EndedAt   time.Time `json:"ended_at,omitempty"`
}

// Event describes instantaneous diagnostic activity without runtime handles.
type Event struct {
	Kind         string             `json:"kind"`
	Time         time.Time          `json:"time"`
	Context      SpanContext        `json:"context"`
	Attributes   map[string]string  `json:"attributes,omitempty"`
	Measurements map[string]float64 `json:"measurements,omitempty"`
}

// Processor observes synchronous lifecycle notifications outside runtime locks.
// Implementations must support concurrency, return promptly, and honor flush deadlines.
type Processor interface {
	OnTraceStart(context.Context, TraceSnapshot)
	OnTraceEnd(context.Context, TraceSnapshot)
	OnSpanStart(context.Context, SpanSnapshot)
	OnSpanEnd(context.Context, SpanSnapshot)
	OnEvent(context.Context, Event)
	ForceFlush(context.Context) error
	Shutdown(context.Context) error
}

// ProcessorBase supplies no-op methods for processors interested in selected records.
type ProcessorBase struct{}

func (ProcessorBase) OnTraceStart(context.Context, TraceSnapshot) {}
func (ProcessorBase) OnTraceEnd(context.Context, TraceSnapshot)   {}
func (ProcessorBase) OnSpanStart(context.Context, SpanSnapshot)   {}
func (ProcessorBase) OnSpanEnd(context.Context, SpanSnapshot)     {}
func (ProcessorBase) OnEvent(context.Context, Event)              {}
func (ProcessorBase) ForceFlush(context.Context) error            { return nil }
func (ProcessorBase) Shutdown(context.Context) error              { return nil }

// ContextBridge connects native operations to an external instrumentation context.
// Bind must preserve the parent's values, cancellation, and deadline.
type ContextBridge interface {
	Parent(context.Context) SpanContext
	Bind(context.Context, SpanSnapshot) context.Context
}
