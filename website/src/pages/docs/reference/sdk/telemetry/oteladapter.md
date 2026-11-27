---
layout: ../../../../../layouts/Docs.astro
title: "sdk/telemetry/oteladapter API"
---

# sdk/telemetry/oteladapter API


Import `github.com/tfukaza/zenloop/sdk/telemetry/oteladapter`. This reference includes all exported declarations and their source comments.

[Source](https://github.com/tfukaza/zenloop/tree/main/sdk/telemetry/oteladapter)

```go
package oteladapter // import "github.com/tfukaza/zenloop/sdk/telemetry/oteladapter"

Package oteladapter translates native Zenloop observations into OpenTelemetry.

FUNCTIONS

func Inject(ctx context.Context) string
    Inject carries only validated W3C traceparent, never baggage or
    authentication.


TYPES

type Config struct{ ServiceName string }
    Config describes the application service; endpoints use standard OTEL
    variables.

type Processor struct {
	tracing.ProcessorBase

	// Has unexported fields.
}
    Processor owns its private OTel SDK providers and never changes globals.

func NewProcessor(ctx context.Context, c Config) (p *Processor, err error)
    NewProcessor initializes only signals with configured destinations.
    No endpoint means no network traffic.

func (p *Processor) Bind(ctx context.Context, s tracing.SpanSnapshot) context.Context
    Bind creates the SDK span before native notifications and nested
    instrumentation.

func (p *Processor) ForceFlush(ctx context.Context) error
    ForceFlush drains completed records without ending active spans.

func (p *Processor) LogHandler() slog.Handler
    LogHandler exports ordinary slog diagnostics through this private logging
    provider.

func (p *Processor) OnEvent(ctx context.Context, e tracing.Event)
    OnEvent emits metadata-only structured diagnostics.

func (p *Processor) OnSpanEnd(ctx context.Context, s tracing.SpanSnapshot)
    OnSpanEnd records terminal attributes and aggregates measurements before
    batching.

func (p *Processor) OnSpanStart(ctx context.Context, s tracing.SpanSnapshot)
    OnSpanStart updates metrics after the context bridge has established the
    span.

func (p *Processor) Parent(ctx context.Context) tracing.SpanContext
    Parent imports ambient OTel identity into native parentage.

func (p *Processor) Shutdown(ctx context.Context) error
    Shutdown releases providers after their borrowing sessions have closed.
```
