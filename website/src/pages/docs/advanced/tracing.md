---
layout: ../../../layouts/Docs.astro
title: "Tracing and telemetry"
---

# Tracing and telemetry


Native traces, pluggable JSON and OpenTelemetry processors, operation ownership, content controls, and worker propagation.

## Detailed contract and examples

## Tracing and telemetry

Zenloop records agent activity through a native tracing provider. Processors choose
how to store or export that activity. The core tracing package does not import
OpenTelemetry or perform network I/O. Session transcripts remain a separate,
inspection-only record of conversation changes.

## Choose a destination

Pass a provider to session configuration. Children inherit it. A nil provider
records nothing; sessions never shut down borrowed providers.

```go
processor, err := oteladapter.NewProcessor(ctx, oteladapter.Config{
    ServiceName: "review-agent",
})
if err != nil { return err }
traces, err := tracing.NewProvider(tracing.Config{
    Processors: []tracing.Processor{
        jsontrace.NewProcessor(os.Stderr),
        processor,
    },
})
if err != nil { return err }
session, err := sdk.NewSession(ctx, root, sdk.SessionConfig{Tracing: traces})
```

Run `go run ./examples/tracing` for a complete deterministic example with no model credentials or paid inference.

Import `sdk/tracing`, `sdk/telemetry/jsontrace`, and
`sdk/telemetry/oteladapter` from `github.com/tfukaza/zenloop`.
Configure an OTLP destination before constructing the OTel processor:

```sh
export OTEL_EXPORTER_OTLP_ENDPOINT=http://localhost:4318
export OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf
```

HTTP/protobuf is the default. Select `grpc` for gRPC. Signal-specific endpoint and
protocol variables override general variables. No endpoint means no network export.
`OTEL_SDK_DISABLED=true` disables this adapter while other processors keep working.
The processor owns private official Go OTel SDK providers and does not replace
process-wide providers. Ordinary diagnostics use `slog`; add the processor's
`LogHandler()` to an application's logger when those diagnostics should also export.

For a local file, open an application-owned file with restrictive permissions and
pass it to `jsontrace.NewProcessor(file)`. Records are newline-delimited JSON.
Concurrent writes are serialized. Short writes and other errors are reported by
`ForceFlush` and `Shutdown`; the processor does not close its writer. Waiting for
the writer gate honors cancellation. A supplied writer or legacy `Flush()` must
return promptly; `Flush(context.Context)` is preferred when available. Writes can
apply backpressure. `jsontrace.WithStarts(false)` selects completion records rather
than start notifications. The CLI installs a stderr recorder and enables starts
with `--verbose`; stdout remains the agent result.

## Lifecycle and custom processors

A processor implements native trace/span start and end notifications, instantaneous
`OnEvent` notifications, `ForceFlush`, and `Shutdown`. Embed `tracing.ProcessorBase`
when only selected methods are needed. Snapshot maps are independently owned by
each notification and processor. Notifications are synchronous and can overlap
between operations; processors must be thread-safe and return promptly. They must
not synchronously wait for work that depends on their callback returning.

A session trace lasts until session cleanup. Task and model spans end independently.
Tool invocation spans include hooks, with nested implementation spans isolating
actual execution. Background execution remains open until the implementation exits,
even if its originating task has already ended. Wait cancellation does not end work.

Close sessions and workers before shutting down their shared provider:

```go
if err := session.Close(cleanupCtx); err != nil { return err }
if err := traces.Shutdown(cleanupCtx); err != nil { return err }
```

Use a fresh bounded cleanup context after the task's context is canceled.
`ForceFlush` exports completed records without completing active spans. Concurrent
shutdown callers join one cleanup. Callback panics produce fixed diagnostics and
do not prevent other processors from receiving the notification. Flushing and
shutdown preserve their error results. Finish emission and flushing before shutdown.

At most one processor implements `tracing.ContextBridge`. The OTel bridge imports
ambient parent context and binds active OTel spans during execution, so nested
instrumentation sees the actual operation. It preserves native IDs using the SDK's
ID generator extension. Export batching and delivery belong to the official OTel
processors; there is no additional native export queue.

## Records and measurements

| Activity | Information |
| --- | --- |
| Session and task | IDs, parentage, timestamps, duration, terminal classification |
| Primary model | Selected model/client/provider, purpose, duration, reported token totals and optional cache/reasoning details |
| Compaction | Actual compaction activity and its auxiliary model calls |
| Tool invocation | Tool and call identity, background work identity, outcome |
| Tool implementation | Execution duration and input/output byte counts |
| Worker RPC and execution | Separate caller/worker spans linked by traceparent and execution identity |
| Coordination | Scheduling, delivery, wake, and messaging diagnostic events |

Metrics use seconds for durations and separate instruments for invocation,
implementation, and worker operations. Primary and compaction generation calls
record usage once; task summaries do not increment token metrics. Cached and
reasoning tokens preserve provider semantics and are not added to totals.
Session/task/call IDs and payloads stay out of metric labels. Exporter delivery is
best effort: bounded queues may drop records during an outage. Native state and
agent results remain independent of export success.

## Content and isolation

Payload capture defaults off. `tracing.Config.Content` explicitly enables model
input/output, tool arguments/results, or error content. Its filter sees the original
enabled field before UTF-8-safe truncation. Filtering failures omit content. Field
and per-record capture budgets are bounded to 4 KiB and 16 KiB respectively;
applications may configure smaller budgets. Credentials, HTTP headers, and opaque
provider replay data are never automatically captured.

Supply `Tracing` independently to tool-worker client and server configurations.
Only validated version-00 W3C `traceparent` is propagated. Authorization headers,
baggage, tracestate, arbitrary metadata, and host tool context remain excluded.
Worker tools still receive worker-local context and dependencies. Separate worker
credentials and isolation requirements remain unchanged by observability.

## Performance evaluation

`examples/tracing/benchmark` is a deterministic synthetic workload with disabled,
JSON, OTel, and combined modes. It performs no inference. Run its receiver in a
separate process to avoid charging receiver CPU to the agent:

```sh
go build -o /tmp/tracing-benchmark ./examples/tracing/benchmark
/tmp/tracing-benchmark -receiver 127.0.0.1:14318
## In another terminal:
OTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:14318 \
  /tmp/tracing-benchmark -mode both -rate 1000 -seconds 10
```

The benchmark reports process CPU as a percentage of one core, allocations, and
retained heap. Measure RSS separately with operating-system tools. The receiver is
an OTLP test sink, not a production Collector. Measure real Collector/backend costs
separately. Metadata workload results do not predict payload-capture or outage costs.

### Local benchmark results

Measured on Apple M4/macOS with Go 1.27.3 and OTel SDK 1.47.0. Each healthy case is the median of three two-second samples after warm-up. A synthetic operation has eight metadata attributes and byte-count measurements. The combined payload case adds a captured 4 KiB field. Same-binary comparisons exclude code-size and production Collector costs.

| Rate | Mode | CPU (% of one core) | Median RSS (MiB) | Retained heap (MiB) |
| --- | --- | ---: | ---: | ---: |
| 0/s | disabled | 0.00 | 16.6 | 0.53 |
| 0/s | json | 0.00 | 17.4 | 0.55 |
| 0/s | otel | 0.04 | 24.5 | 2.55 |
| 0/s | both | 0.03 | 24.5 | 2.57 |
| 100/s | disabled | 0.14 | 16.6 | 0.53 |
| 100/s | json | 0.35 | 17.6 | 0.55 |
| 100/s | otel | 0.68 | 24.7 | 2.53 |
| 100/s | both | 0.96 | 25.1 | 2.55 |
| 1000/s | disabled | 0.12 | 16.6 | 0.53 |
| 1000/s | json | 0.82 | 20.6 | 0.55 |
| 1000/s | otel | 3.57 | 28.6 | 2.54 |
| 1000/s | both | 4.08 | 30.0 | 2.55 |
| 1000/s | both + 4 KiB | 4.96 | 36.41 | 2.55 |

The HTTP 503 outage checks each ran one sample: both clients still emitted 2,000 operations in two seconds. Final flush consumed its five-second deadline and reported export failures. Peak RSS was 32.4 MiB (0 payload bytes), 37.0 MiB (4096 payload bytes). These short checks establish deadline behavior and observed memory, not a long-running memory bound. Outage CPU percentages use the longer wall interval including flush and are not comparable to healthy emission CPU.

Raw samples and methodology are in [tracing-benchmark-results.json](https://github.com/tfukaza/zenloop/blob/main/docs/tracing-benchmark-results.json). Reproduce with `python3 scripts/tracing_bench.py`; use `--outage-only --samples 1` for bounded failure checks. The harness bounds startup, flush, shutdown, and child-process runtime.


## API reference

[Exported types, fields, functions, and methods](/docs/reference/sdk/tracing/).


## Continue reading

- [Deterministic agent teams](/docs/advanced/orchestration/)
- [Provider clients and authentication](/docs/advanced/authentication/)
- [Container deployment and tool isolation](/docs/advanced/tool-workers/)
