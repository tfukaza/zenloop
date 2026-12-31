---
slug: advanced/tracing
api: sdk/tracing
---

# Agent tracing

Tracing records session, task, model, and tool activity. Pass a provider to the root session and choose processors to write local JSON or export OpenTelemetry. Child sessions borrow the same provider. The host closes it after its sessions and workers have shut down.

## Tracing APIs

| API | Behavior |
| --- | --- |
| `SessionConfig.Tracing` | Enables tracing for the root and descendants. A nil provider records nothing. |
| `tracing.NewProvider` | Creates a provider with the selected processors. |
| `jsontrace.NewProcessor` | Writes JSON records to a caller-owned writer. |
| `oteladapter.NewEnvironmentProcessor` | Creates an OpenTelemetry processor using OTLP environment settings. |
| `Provider.ForceFlush` / `Shutdown` | Flushes completed records or shuts down the owned processors. |

## Choose a destination

Pass a provider to session configuration. Children inherit it. A nil provider
records nothing; sessions never shut down borrowed providers.

```go
processor, err := oteladapter.NewEnvironmentProcessor(ctx, oteladapter.Config{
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

Run `go run ./sdk/examples/tracing` for a complete deterministic example with no model credentials or paid inference.

Import `sdk/tracing`, `sdk/tracing/jsontrace`, and
`sdk/tracing/oteladapter` from `github.com/tfukaza/zenloop`.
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

Processors match records by name. Span kinds (`tracing.KindModel` and its
siblings), event kinds (`tracing.EventToolStart` and its siblings), and outcomes
(`tracing.OutcomeSuccess`, `OutcomeTimeout`, `OutcomeCanceled`, `OutcomeError`)
are exported constants. `tracing.Outcome(err)` applies the runtime's error
classification. `tracing.IsStartEvent` selects the native start events that
`jsontrace.WithStarts(false)` omits; application-defined event kinds are never
start events. `tracing.CompletedEvent(kind)` names the log record the OTel
processor emits when a span of that kind ends.

A session trace lasts until session cleanup. Task and model spans end independently.
An agent's session span ends when the `Close`, `Cancel`, or `Delete` that ends the
agent finishes its cleanup. Its outcome is an error when that agent's cleanup
failed or a descendant ended by the same request failed its cleanup. An ancestor
ended by a later request keeps its own outcome; `Close` and `WaitClosed` still
report every failure in the subtree.
The completed agent span reports `tasks_finished`, `model_calls`, and
`task_tool_calls`. They count that agent's runs, including
failed and canceled runs, using each run's call counts. Child runs and
independent background execution are traced separately. Restore starts new
lifetime totals for the restored instance.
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
| Task completion (`task_end`) | `model_calls` and `tool_calls` totals for the task, matching its result |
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
input/output, tool arguments/results, or error content. Error content is the
error's message, recorded beside its `outcome` classification. Its filter sees the original
enabled field before UTF-8-safe truncation. Filtering failures omit content. Field
and per-record capture budgets are bounded to 4 KiB and 16 KiB respectively;
applications may configure smaller budgets. Captured values are attributes whose
keys join `tracing.ContentAttributePrefix` and a content kind such as
`tracing.ContentModelInput`, giving `content.model_input`; only those values count
against the per-record budget. Credentials, HTTP headers, and opaque
provider replay data are never automatically captured.

Supply `Tracing` independently to tool-worker client and server configurations.
Only validated version-00 W3C `traceparent` is propagated. Authorization headers,
baggage, tracestate, arbitrary metadata, and host tool context remain excluded.
Worker tools still receive worker-local context and dependencies. Separate worker
credentials and isolation requirements remain unchanged by observability.
