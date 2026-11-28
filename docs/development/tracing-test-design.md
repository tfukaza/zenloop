# Native tracing test design

Pre-implementation independent test review, November 15, 2026. This describes
observable assertions for the approved native Provider, immutable lifecycle
snapshots, typed events, JSON writer, and optional official OpenTelemetry adapter.
It does not require a vendor SDK in the core or revive diagnostic callback APIs.

## Fixtures and boundaries

Core tests use `tracing_test`, public APIs, and a mutex-protected recording
processor. It stores independent copies of each callback argument and records
callback order. A second deliberately mutating processor tests isolation. Do not
use the provider's own clone/conversion helpers to construct expected values.
Use fixed valid parent IDs supplied at the context boundary; assert generated IDs
are valid, nonzero, distinct, and related correctly, never exact random values.

SDK tests drive real sessions with small scripted `model.Model` implementations
and `internal/tooltest.Fixture` tools. Each model checks relevant requests and
fails on unexpected extra calls. Use entered/release/completed channels for
concurrency, background work, cancellation, and flush gates. Every gate has
failure cleanup; every wait has a deadline. Worker tests extend the existing
real TCP/mTLS fixtures, preserving their authorization and metadata tests.
Adapter tests use official in-memory SDK exporters/readers; no collector,
network, credentials, inference, process-global OTel provider, or settling sleeps.

## Native lifecycle and snapshots

1. Start one trace, one task span, one nested model span; emit a typed usage event;
   end model, task, trace. Assert one callback per start/end and event; the ordered
   sequence is trace-start, task-start, model-start, event, model-end, task-end,
   trace-end. End snapshots retain each start's context/name/kind/parent, carry
   nonzero end times, nonnegative durations, supplied outcome, and supplied
   attributes and measurements. Events retain the emitting span context.
2. Use parent trace ID `11111111111111111111111111111111` and parent span ID
   `2222222222222222`. A new child inherits the trace ID and records that parent;
   siblings have distinct span IDs. With no parent a fresh trace ID is generated.
   Run two roots interleaved and verify no cross-root parent or attribute leakage.
3. Mutate input attribute/measurement maps after StartSpan and End, a previously
   returned snapshot, and maps passed to processor A. Processor B and later
   lifecycle snapshots must retain the original values. Include event-owned
   nested mutable fields where the actual typed event API contains them.
4. End a handle twice, concurrently as well as sequentially: each handle has one
   end callback and its first accepted result remains stable. Exercise concurrent
   siblings under `-race`; assert identities and counts, not sibling ordering.
5. A processor callback reads a provider snapshot or starts an unrelated span.
   Completion without deadlock establishes that application code is not called
   under provider state locks. Avoid recursively triggering the same callback.
6. Disabled provider emits no processor callbacks and preserves the caller's
   cancellation/deadline/value context. It must remain safe across the same
   Start/Emit/End call pattern as the enabled provider.

## Optional context bridge and ownership

A bridge fixture implements only Parent(ctx) and Bind(ctx, SpanSnapshot). Give
an outer context a unique value and deadline. Assert Parent receives it; Bind
receives the newly allocated native IDs; returned context retains the value and
cancellation. Start a nested span from that returned context and assert its parent
is the active child, not the original outer span. Without a bridge native nesting
still works. A fake invalid/empty parent must not produce zero native IDs.

Share one application-owned provider between two independent sessions. Closing
one session ends its own trace but neither shuts down that provider nor prevents
the second session from exporting. Only the explicit provider owner invokes
ForceFlush/Shutdown. Shutdown and flush propagate the caller's context and
processor errors according to the documented policy. Gate a processor flush,
cancel its context, and assert prompt completion without canceling SDK work.
Assert ForceFlush does not end live spans. After shutdown, repeat shutdown and
exercise the documented terminal behavior. A processor that panics in a callback
must produce a safe diagnostic while a later processor still receives that
callback; verify no panic string or content is leaked as a raw error.
Do not let cleanup reuse the already-canceled test operation context.

## Runtime integration and errors

The root session owns its trace until Close joins descendants. Child sessions
provide parent ancestry; task spans contain model/tool/background/compaction work. Tool call spans
include operational hooks; nested tool_execution spans cover implementations only.
The implementation context must equal the tool_execution identity, with exact
task -> tool -> tool_execution ancestry.
Background spans attach to their originating task and may outlive that task;
tracing must not prolong their cancellation lifetime.

- A two-round model script returns calls `a` and `b`, then a completion. Both tools
  block behind separate gates. Assert one task span, two model spans, two tool
  spans, exact tool call/name association, and retained session/task identity.
  Release b before a: tool completion follows actual completion while committed
  tool results still follow declaration order. Task ends after foreground tools.
- On a second task in the same session assert a distinct task span under the same
  session trace. A child session has its own session identity and the documented
  parent relation; child close leaves its sibling and shared provider usable.
- Table-drive provider error, malformed response, before-model rejection,
  recoverable tool error, and task cancellation. Assert started spans end exactly
  once, correct failure/canceled outcomes, and absent spans for work never entered.
  A recoverable tool failure marks that tool; a subsequent successful answer must
  not turn the whole task into a failed task. Assert errors with `errors.Is` where
  error identity is part of the public contract, not exact rendered text.
- Background tool enters, originating task completes, then work is released.
  Assert work remains trace-correlated and has not ended at task completion; its
  eventual end happens once. A child span may outlive its ended parent. Root close
  cancels/joins work before ending the session trace. Test canceled work separately
  from successful detached work; never assert task end waits for background work.
- Force actual compaction with a small window and a scripted summary model;
  validate the summary request, preserved conversation, one compaction lifecycle,
  and summary-model ancestry. Script a summary failure and assert span closure and
  the existing runtime failure/recovery behavior, rather than inventing recovery.
- Migrate existing delivery/scheduling, turn-end, usage, transcript, callback-list,
  and messaging assertions onto native processors while preserving their durable
  behavior. Preserve existing operational callbacks and committed-state notices.

## Privacy and bounded content

Default-off tests put distinct sentinels in system/user prompts, reasoning,
answers, tool arguments/results, native replay metadata, credentials, error text,
and baggage. Collect every callback and serialized/exported artifact; assert none
of the sensitive content sentinels appears. Safe identity, durations, counts,
usage, tool/model names, and outcome still appear where specified. Testing only
JSON would miss leaks through processor snapshots or OTel attributes.

With content explicitly enabled, only model input/output, tool arguments/results,
and sanitized errors are eligible; credentials, headers, and native replay remain
excluded. Verify the filter receives content before truncation. Supply nested
secret-bearing tool JSON and plain-text content to exercise filtering before
truncation. Use 4095/4096/4097-byte ASCII and multibyte UTF-8 strings, then multiple
fields exceeding 16384 aggregate bytes. Assert each emitted content field is at
most 4096 bytes, the documented content record budget is at most 16384 bytes,
valid UTF-8/JSON is preserved, and truncation cannot expose a filtered suffix.
The public contract must state whether 16 KiB counts content values or serialized
record bytes; tests must use that definition rather than silently choosing one.

## JSON writer

Decode newline-delimited output with `encoding/json` and assert literal expected
record kinds, native trace/span/parent IDs, typed event payload, outcome and numeric
measurements. Start/end records for one span correlate; concurrent writes remain
whole decodable records. Use a writer that returns a sentinel error and one that
short-writes to verify documented error reporting and flush/shutdown behavior.
Writer ownership must be explicit: an application-owned writer is not closed
unless that responsibility was explicitly transferred. Avoid golden timestamps.

## Official OpenTelemetry adapter

Use official trace SDK in-memory exporter, log SDK exporter, and metric manual
reader. Start an external parent with the fixed IDs above. Native tracing starts a
child through the bridge. Assert exported OTel span TraceID/SpanID exactly equal
native IDs, external ParentSpanID survives, and child native IDs are visible in
the active OTel context passed to a fake model and a local tool. Starting another
ordinary OTel child from that context must select the native span as parent.
This catches adapters that merely attach native IDs as attributes.

Emit one typed event; inspect the exported log's TraceID and SpanID against the
native emitting span, not only its attributes. Supply known usage (input 7,
output 3, cached 2) and one tool duration; collect metrics and assert expected
instrument names/units, observations and attribution without double-counting
cached tokens. Flush before collection as required by SDK readers. In combined
JSON+OTel mode both exporters observe the same native contexts and exactly one
copy of each lifecycle/event; OTel must not allocate a competing native identity.
Check start/end failures and cancellation use the documented status mapping.

## Worker propagation

On a real worker Execute, inspect incoming metadata: exactly one valid W3C
traceparent matches the active host tool span. Give the host outgoing metadata
`authorization`, `cookie`, `baggage`, `tracestate`, and a private marker; none may
cross. Handler context contains the propagated traceparent through the native
context API, but does not gain host Agent/Work/Clients or arbitrary context values.
Cover no parent, malformed traceparent, duplicate values and valid unsampled flag
without changing worker authentication. Existing forbidden-metadata security
coverage survives; do not replace it with an allow-all propagator test.

## Validation and benchmarks

Run focused native/adapter/runtime/worker/messaging packages, then `go test -race
./...`, `go vet ./...`, `go test -tags zenloop_all ./code/cmd/zlc`, and
`sh scripts/check-builds.sh`. Confirm dependency isolation with the existing build
check's dependency mechanism, not brittle test scans of source import strings.
Search consumers for obsolete diagnostic OnEvent types/fields; update examples
and docs in the cutover. Operational callbacks with independent contracts remain.

Add benchmarks using the same fixed single-model/one-tool script for disabled,
JSON, OTel and both. Report ns/op, B/op and allocs/op with ReportAllocs; JSON writes
to io.Discard and OTel exports in-process without retained unbounded samples.
Wait for owned work each iteration; flush/shutdown outside measured steady-state
work, with a separate benchmark only if lifecycle cost matters. Record baseline
and final runs; do not hard-code noisy nanosecond thresholds into unit tests.

## Independent review result

Approved for production implementation after confirming root-session trace
ownership, background lifetime, borrowed-provider ownership, callback panic
recovery, and eligible content fields with the implementer. Precisely document
16 KiB record accounting, post-shutdown behavior, metric names/units, and status
mapping as those API paths are implemented. These are contract decisions, not
requests for added features. Main bugs this design rejects are independent OTel IDs,
context replacement, processor snapshot aliasing, premature background end,
provider shutdown by one borrower, privacy leaks before JSON export, and worker
forwarding of arbitrary metadata. No production files were changed by this review.
