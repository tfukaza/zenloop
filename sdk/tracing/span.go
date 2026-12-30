package tracing

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"maps"
	"sync"
	"time"
)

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

func clone(s SpanSnapshot) SpanSnapshot {
	s.Operation.Attributes = maps.Clone(s.Operation.Attributes)
	s.Result.Attributes = maps.Clone(s.Result.Attributes)
	s.Measurements = maps.Clone(s.Measurements)
	return s
}

func (p *Provider) snapshot(s SpanSnapshot) SpanSnapshot {
	s = clone(s)
	p.limitContent(s.Operation.Attributes, s.Result.Attributes)
	return s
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

type providerKey struct{}

// FromContext returns the provider of the enclosing operation, or nil.
func FromContext(ctx context.Context) *Provider {
	p, _ := ctx.Value(providerKey{}).(*Provider)
	return p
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

func validParent(c SpanContext) bool {
	return validID(c.TraceID, 32) && (c.SpanID == "" || validID(c.SpanID, 16))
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

func id(n int) string {
	b := make([]byte, n)
	if _, e := rand.Read(b); e != nil {
		panic(e)
	}
	return hex.EncodeToString(b)
}
