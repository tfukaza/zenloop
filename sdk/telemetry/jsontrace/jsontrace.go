// Package jsontrace records native traces as newline-delimited JSON.
package jsontrace

import (
	"context"
	"encoding/json"
	"github.com/tfukaza/zenloop/sdk/tracing"
	"io"
)

// Processor serializes writer access and retains write errors for ForceFlush.
// The writer remains application-owned; writes may apply backpressure.
type Processor struct {
	gate   chan struct{}
	w      io.Writer
	err    error
	starts bool
}

// Option configures a JSON processor before use.
type Option func(*Processor)

// WithStarts controls recording operation starts; completions are always recorded.
func WithStarts(enabled bool) Option { return func(p *Processor) { p.starts = enabled } }

// NewProcessor records lifecycle snapshots to w without taking ownership of it.
func NewProcessor(w io.Writer, options ...Option) *Processor {
	p := &Processor{w: w, starts: true, gate: make(chan struct{}, 1)}
	for _, o := range options {
		o(p)
	}
	return p
}
func (p *Processor) write(kind string, data any) {
	p.gate <- struct{}{}
	defer func() { <-p.gate }()
	if p.err != nil {
		return
	}
	p.err = json.NewEncoder(completeWriter{p.w}).Encode(struct {
		Kind string `json:"kind"`
		Data any    `json:"data"`
	}{kind, data})
}

// completeWriter rejects partial records even when a writer omits the error.
type completeWriter struct{ io.Writer }

func (w completeWriter) Write(b []byte) (int, error) {
	n, err := w.Writer.Write(b)
	if n < len(b) && err == nil {
		err = io.ErrShortWrite
	}
	return n, err
}

func (p *Processor) OnTraceStart(_ context.Context, s tracing.TraceSnapshot) {
	if p.starts {
		p.write("trace.started", s)
	}
}
func (p *Processor) OnTraceEnd(_ context.Context, s tracing.TraceSnapshot) {
	p.write("trace.completed", s)
}
func (p *Processor) OnSpanStart(_ context.Context, s tracing.SpanSnapshot) {
	if p.starts {
		p.write("span.started", s)
	}
}
func (p *Processor) OnSpanEnd(_ context.Context, s tracing.SpanSnapshot) {
	p.write("span.completed", s)
}
func (p *Processor) OnEvent(_ context.Context, e tracing.Event) {
	if !p.starts {
		switch e.Kind {
		case tracing.EventTaskStart, tracing.EventModelStart, tracing.EventToolStart, tracing.EventWorkStart:
			return
		}
	}
	p.write("event", e)
}

// ForceFlush waits for ongoing writes within ctx and reports retained write errors.
// Writers may implement Flush(context.Context) error or Flush() error; a plain
// Flush must return promptly because it cannot be interrupted by the processor.
func (p *Processor) ForceFlush(ctx context.Context) error {
	select {
	case p.gate <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-p.gate }()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if p.err != nil {
		return p.err
	}
	if f, ok := p.w.(interface{ Flush(context.Context) error }); ok {
		return f.Flush(ctx)
	}
	if f, ok := p.w.(interface{ Flush() error }); ok {
		return f.Flush()
	}
	return nil
}

// Shutdown flushes records without closing the writer.
func (p *Processor) Shutdown(ctx context.Context) error { return p.ForceFlush(ctx) }
