// Package tracing defines Zenloop-native execution records independent of exporters.
package tracing

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"sync"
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

// Config transfers processor lifecycle ownership to a provider.
type Config struct {
	Content    ContentConfig
	Processors []Processor
	Logger     *slog.Logger
}

// Provider owns processors. Sessions borrow it; close sessions and finish
// ForceFlush calls before Shutdown. Concurrent Shutdown calls are safe.
// After shutdown begins, lifecycle calls are disabled and ForceFlush waits for
// shutdown and returns its result without invoking processors again.
type Provider struct {
	content    ContentConfig
	processors []Processor
	bridge     ContextBridge
	logger     *slog.Logger
	mu         sync.Mutex
	closed     bool
	once       sync.Once
	done       chan struct{}
	err        error
}

// NewProvider snapshots configuration and permits at most one context bridge.
func NewProvider(c Config) (*Provider, error) {
	if c.Content.MaxBytesPerField < 0 || c.Content.MaxBytesPerField > 4096 || c.Content.MaxBytesPerRecord < 0 || c.Content.MaxBytesPerRecord > 16384 {
		return nil, fmt.Errorf("tracing content limits must be within 4096 bytes per field and 16384 bytes per record")
	}
	if c.Content.MaxBytesPerField == 0 {
		c.Content.MaxBytesPerField = 4096
	}
	if c.Content.MaxBytesPerRecord == 0 {
		c.Content.MaxBytesPerRecord = 16384
	}
	p := &Provider{content: c.Content, processors: append([]Processor(nil), c.Processors...), logger: c.Logger, done: make(chan struct{})}
	if p.logger == nil {
		p.logger = slog.Default()
	}
	for _, v := range p.processors {
		if v == nil || reflect.ValueOf(v).Kind() == reflect.Pointer && reflect.ValueOf(v).IsNil() {
			return nil, fmt.Errorf("nil tracing processor")
		}
		if b, ok := v.(ContextBridge); ok {
			if p.bridge != nil {
				return nil, fmt.Errorf("multiple tracing context bridges")
			}
			p.bridge = b
		}
	}
	return p, nil
}
func (p *Provider) enabled() bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return !p.closed
}

func (p *Provider) invoke(f func() error) (err error) {
	defer func() {
		if recover() != nil {
			p.logger.Error("tracing processor callback failed")
			err = errors.New("tracing processor callback panicked")
		}
	}()
	return f()
}

func (p *Provider) dispatch(f func(Processor)) {
	if !p.enabled() {
		return
	}
	for _, v := range p.processors {
		_ = p.invoke(func() error { f(v); return nil })
	}
}

func validID(s string, size int) bool {
	if len(s) != size {
		return false
	}
	nonzero := false
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
		nonzero = nonzero || c != '0'
	}
	return nonzero
}

func validParent(c SpanContext) bool {
	return validID(c.TraceID, 32) && (c.SpanID == "" || validID(c.SpanID, 16))
}

func (p *Provider) parent(ctx context.Context) SpanContext {
	parent := Context(ctx)
	if validParent(parent) {
		return parent
	}
	parent = SpanContext{}
	if p.bridge != nil {
		_ = p.invoke(func() error { parent = p.bridge.Parent(ctx); return nil })
	}
	if !validParent(parent) || parent.SpanID == "" {
		return SpanContext{}
	}
	return parent
}

func id(n int) string {
	b := make([]byte, n)
	if _, e := rand.Read(b); e != nil {
		panic(e)
	}
	return hex.EncodeToString(b)
}

type contextKey struct{}

// Context returns the native operation identity carried by ctx.
func Context(ctx context.Context) SpanContext {
	v, _ := ctx.Value(contextKey{}).(SpanContext)
	return v
}

// WithContext attaches identity while retaining the original lifetime and values.
func WithContext(ctx context.Context, c SpanContext) context.Context {
	return context.WithValue(ctx, contextKey{}, c)
}

// Trace is a session trace handle. End is safe to call repeatedly.
type Trace struct {
	p    *Provider
	ctx  context.Context
	s    TraceSnapshot
	once sync.Once
}

// StartTrace starts a native trace, joining an existing parent trace when present.
func (p *Provider) StartTrace(ctx context.Context, name string) (context.Context, *Trace) {
	if !p.enabled() {
		return ctx, nil
	}
	parent := p.parent(ctx)
	if parent.TraceID == "" {
		parent.TraceID = id(16)
		parent.Flags = 1
	}
	ctx = WithContext(ctx, parent)
	t := &Trace{p: p, ctx: ctx, s: TraceSnapshot{ID: parent.TraceID, Name: name, StartedAt: time.Now()}}
	p.dispatch(func(v Processor) { v.OnTraceStart(ctx, t.s) })
	return ctx, t
}

// End publishes trace completion without shutting down its provider.
func (t *Trace) End() {
	if t == nil || t.p == nil {
		return
	}
	t.once.Do(func() { t.s.EndedAt = time.Now(); t.p.dispatch(func(v Processor) { v.OnTraceEnd(t.ctx, t.s) }) })
}

// Span is an operation handle. End publishes exactly one completion.
type Span struct {
	p    *Provider
	ctx  context.Context
	s    SpanSnapshot
	once sync.Once
}

func clone(s SpanSnapshot) SpanSnapshot {
	s.Operation.Attributes = maps.Clone(s.Operation.Attributes)
	s.Result.Attributes = maps.Clone(s.Result.Attributes)
	s.Measurements = maps.Clone(s.Measurements)
	return s
}

// StartSpan starts an operation and binds optional external instrumentation.
func (p *Provider) StartSpan(ctx context.Context, o Operation) (context.Context, *Span) {
	if !p.enabled() {
		return ctx, nil
	}
	parent := p.parent(ctx)
	c := SpanContext{TraceID: parent.TraceID, SpanID: id(8), Flags: parent.Flags}
	if c.TraceID == "" {
		c.TraceID = id(16)
		c.Flags = 1
	}
	o.Attributes = maps.Clone(o.Attributes)
	s := &Span{p: p, s: SpanSnapshot{Operation: o, Context: c, Parent: parent, StartedAt: time.Now()}}
	if p.bridge != nil {
		_ = p.invoke(func() error {
			if bound := p.bridge.Bind(ctx, p.snapshot(s.s)); bound != nil {
				ctx = bound
			}
			bound := p.bridge.Parent(ctx)
			if bound.TraceID == c.TraceID && bound.SpanID == c.SpanID {
				c.Flags = bound.Flags
				s.s.Context.Flags = bound.Flags
			}
			return nil
		})
	}
	ctx = WithContext(ctx, c)
	ctx = context.WithValue(ctx, providerKey{}, p)
	s.ctx = ctx
	p.dispatch(func(v Processor) { v.OnSpanStart(ctx, p.snapshot(s.s)) })
	return ctx, s
}

// End records the runtime's terminal measurements; repeated calls do nothing.
func (s *Span) End(r Result) {
	if s == nil || s.p == nil {
		return
	}
	s.once.Do(func() {
		s.s.EndedAt = time.Now()
		s.s.Duration = s.s.EndedAt.Sub(s.s.StartedAt)
		s.s.Result = r
		s.s.Result.Attributes = maps.Clone(r.Attributes)
		s.s.Measurements = maps.Clone(r.Measurements)
		s.p.dispatch(func(v Processor) { v.OnSpanEnd(s.ctx, s.p.snapshot(s.s)) })
	})
}

// Emit publishes a diagnostic event. Payload maps are independently copied for each processor.
func (p *Provider) Emit(ctx context.Context, e Event) {
	if e.Time.IsZero() {
		e.Time = time.Now()
	}
	e.Context = Context(ctx)
	p.dispatch(func(v Processor) {
		c := e
		c.Attributes = maps.Clone(e.Attributes)
		p.limitContent(c.Attributes)
		c.Measurements = maps.Clone(e.Measurements)
		v.OnEvent(ctx, c)
	})
}

// ForceFlush drains completed records without ending active operations.
func (p *Provider) ForceFlush(ctx context.Context) error {
	if p == nil {
		return nil
	}
	if !p.enabled() {
		return p.shutdownResult(ctx)
	}
	var result error
	for _, v := range p.processors {
		if err := ctx.Err(); err != nil {
			return errors.Join(result, err)
		}
		result = errors.Join(result, p.invoke(func() error { return v.ForceFlush(ctx) }))
	}
	return result
}

// Shutdown shuts owned processors down once. ctx bounds waiting as well as processor cleanup.
func (p *Provider) Shutdown(ctx context.Context) error {
	if p == nil {
		return nil
	}
	p.once.Do(func() {
		p.mu.Lock()
		p.closed = true
		p.mu.Unlock()
		go func() {
			defer close(p.done)
			for _, v := range p.processors {
				p.err = errors.Join(p.err, p.invoke(func() error { return v.Shutdown(ctx) }))
			}
		}()
	})
	return p.shutdownResult(ctx)
}

func (p *Provider) shutdownResult(ctx context.Context) error {
	select {
	case <-p.done:
		return p.err
	case <-ctx.Done():
		return ctx.Err()
	}
}
