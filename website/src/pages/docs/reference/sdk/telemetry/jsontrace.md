---
layout: ../../../../../layouts/Docs.astro
title: "sdk/telemetry/jsontrace API"
---

# sdk/telemetry/jsontrace API


Import `github.com/tfukaza/zenloop/sdk/telemetry/jsontrace`. This reference includes all exported declarations and their source comments.

[Source](https://github.com/tfukaza/zenloop/tree/main/sdk/telemetry/jsontrace)

```go
package jsontrace // import "github.com/tfukaza/zenloop/sdk/telemetry/jsontrace"

Package jsontrace records native traces as newline-delimited JSON.

TYPES

type Option func(*Processor)
    Option configures a JSON processor before use.

func WithStarts(enabled bool) Option
    WithStarts controls recording operation starts; completions are always
    recorded.

type Processor struct {
	// Has unexported fields.
}
    Processor serializes writer access and retains write errors for ForceFlush.
    The writer remains application-owned; writes may apply backpressure.

func NewProcessor(w io.Writer, options ...Option) *Processor
    NewProcessor records lifecycle snapshots to w without taking ownership of
    it.

func (p *Processor) ForceFlush(ctx context.Context) error
    ForceFlush waits for ongoing writes within ctx and reports retained write
    errors. Writers may implement Flush(context.Context) error or Flush() error;
    a plain Flush must return promptly because it cannot be interrupted by the
    processor.

func (p *Processor) OnEvent(_ context.Context, e tracing.Event)

func (p *Processor) OnSpanEnd(_ context.Context, s tracing.SpanSnapshot)

func (p *Processor) OnSpanStart(_ context.Context, s tracing.SpanSnapshot)

func (p *Processor) OnTraceEnd(_ context.Context, s tracing.TraceSnapshot)

func (p *Processor) OnTraceStart(_ context.Context, s tracing.TraceSnapshot)

func (p *Processor) Shutdown(ctx context.Context) error
    Shutdown flushes records without closing the writer.
```
