# Resource optimization analysis — November 1, 2026

There is substantial avoidable work in history preparation, native request
construction, and empty remote consumes. Optimize those before changing Valkey,
adding buffer pools, or tuning the Go collector. The 32 MB process target remains
workload-dependent; these findings do not establish achievable RSS savings.

This is an analysis, not an SDK change. Evidence comes from the
[168-trial baseline](resource-baseline.md), its separate diagnostic profiles,
the [queue review](../messaging/queue-performance-review.md), current source and behavioral
tests, and additional local microbenchmarks. No paid inference was used.

| Priority | Candidate | Resources affected | Evidence strength |
|---|---|---|---|
| 1 | Share immutable payloads in internal request snapshots | RAM, allocations, CPU | Direct allocation and retained-heap profiles |
| 2 | Reduce tool-envelope and request encoding intermediates | RAM, allocations, CPU; potentially wire bytes | Native allocation profiles and fixed-input benchmarks |
| 3 | Finish empty non-waiting consumes without a reservation/abort | HTTP requests, Garden/Valkey work, AOF writes, latency | Diagnostic operation counts and source |
| 4 | Avoid full request copies during compaction measurement | RAM and CPU; preserve existing count-call policy | Source and isolated microbenchmark; missing integrated workload |
| 5 | Reduce bounded remote response buffering | RAM and CPU | Earlier queue allocation profile; less important for sparse messages |
| 6 | Reduce actual file-tool copies and redundant opens | RAM, CPU, file operations | Source candidates; not measured by the current resource fixture |

**1. Internal history ownership is the first target.**

[Agent execution](../../../sdk/turn.go) calls public `History()` for every generation.
[messageList.messages](../../../sdk/context_window.go) deep-clones each message,
including every old tool result's byte slice. With a fixed-size result appended
each round, the accumulated payload copied across requests grows quadratically
with the number of rounds. This cost exists without any provider or HTTP.

The fake 16 MiB growth case allocated 4,883 MiB cumulatively and peaked at
130.66 MiB RSS (three-trial medians). Its diagnostic allocation profile assigns
93.94% of sampled allocation bytes to `ToolResult.Clone`. That is allocation
traffic, not 94% of resident RAM or a prediction of a 94% CPU improvement.

The smallest promising change is a private request-snapshot path that allocates
an independent message-order slice but shares immutable stored payloads. Keep
deep copies at public mutable inspection boundaries: `History()`,
`ContextWindow()`, `PreparedRequest.Request()`, and callback snapshots. Freeze
externally supplied replacement content when it enters history. The existing
[model contract](../../../sdk/model/model.go) already requires read-only requests.
Audit adapters and editors to ensure none mutate shared nested data in place.

This also addresses retained memory: the last `ModelObservation.Request` currently
holds a second payload-sized copy alongside history. Sharing immutable content
lets both snapshots reference one payload while preserving the old request's
order, tools, prompt, notices, and token-count semantics. Removing the observation
or clearing it whenever a task ends would break supported behavior. Old content
may legitimately remain live while an observation or application still owns it.

Before changing this path, extend ownership tests to retain an old prepared
request across append, reorder, remove, and replace; count it after those edits;
mutate public snapshots concurrently; and verify generation input and opaque
native replay remain unchanged. Existing prepared-request, context-management,
history-snapshot, and provider-replay tests are useful foundations. Prefer this
local ownership change over a new persistent-history or reference-counting system.

**2. Optimize native construction where the profiles show amplification.**

All four adapters call [ToolResult.Envelope](../../../sdk/model/tools.go) for old tool
results on each request. This marshals an envelope to bytes, converts it to a
string, and then embeds that string in the outer provider JSON. The text-valued
provider fields require JSON string escaping, but temporary representations and
repeated envelope construction are implementation costs.

In the OpenAI growth profile, byte-slice growth under encoding accounts for
49.63% of allocated bytes; tool-result cloning accounts for 11.19% directly;
`Envelope` accounts for 22.42% cumulatively. These overlapping flat/cumulative
categories must not be added together. Primary allocation traffic is 41,493 MiB
against 4,202 MiB of outgoing bodies, about 9.9 allocated bytes per sent byte.

Measure envelope construction and outer encoding separately. First evaluate
reducing full-buffer intermediates and unnecessary growth in
[wire.Encode](../../../sdk/provider/internal/wire/encode.go). If repeated
envelopes remain dominant, evaluate one bounded representation owned by an
immutable result; do not introduce a global history cache. Retaining a serialized
copy of every result can trade allocation savings for worse idle RAM. A writer
interface alone does not prove the encoder stops buffering internally.

An escaping workload is also needed for *tool results*. `tool.Text` and
`Envelope` currently use default `json.Marshal` escaping, while the outer encoder
disables HTML escaping. Code containing `<`, `>`, and `&` can therefore expand
inside tool output despite the outer setting. Preserve decoded data and exact
opaque replay; measure actual request bytes before proposing a representation
change. Existing user-text escaping benchmarks do not cover this nested path.

Validate all four adapters, generation and counting, Unicode/control characters,
large integers, error/work envelopes, native signatures and unknown fields,
provider switching, and concurrent calls. A custom general JSON parser, unsafe
byte/string conversion, or indefinitely retained pool is not justified here.

**3. Empty consumes are a network and durable-storage optimization.**

The separate four-agent remote diagnostic recorded 1,232 Garden HTTP requests,
including 604 `begin_consume` and 604 `abort_consume`, with no delivered messages.
These are task/tool-boundary checks. All 30 primary idle cases had zero changes
in model/peek/consume counts; there is no demonstrated idle polling problem.

[Garden operations](../../../code/broker/operations.go) currently install a reservation even
when a non-waiting consume returns no messages. The
[remote client](../../../code/brokerclient/agent.go) then cleans it up with an abort.
Make an authoritative empty `Wait:false` result complete without retaining a
reservation; let the client omit its abort only when that outcome is confirmed.
For the observed no-message diagnostic, eliminating those 604 aborts would reduce
1,232 requests to 628, approximately 49%. This is an operation-count projection,
not measured CPU, elapsed-time, or fsync savings.

The remaining begin operation still needs sequence/replay reconciliation; an
empty result is not automatically a journal-free operation. Preserve reservations
for `Wait:true`, and preserve cleanup when a submitted result is unknown or a
nonempty handler fails. Test reply loss, canceled begin, concurrent publication,
urgent-only selection, restart/replay, waiting-consumer exclusion, and callback
failure. The existing Garden recovery tests explicitly protect these cases.

Skipping the begin itself based only on “no notification received” is a more
difficult change. Notifications can arrive late, be coalesced, or reconnect;
regular messages can remain after an urgent-only read; a callback can defer a
batch. A simple empty flag can strand work. Keep authoritative checks unless a
separate design proves freshness and delivery-boundary semantics.

This is also the strongest file-I/O candidate. Earlier queue measurements show
empty consume transactions growing AOF, unlike bare read-only `XRANGE`. Remove
unnecessary reservation mutations while retaining `appendfsync always`, durable
publication acknowledgments, and save-before-commit. Do not reduce durability
to improve these numbers.

**4. Compaction's measurement path does additional copying.**

[hybrid](../../../sdk/compaction/measurement.go) calls `Request()` on both current and
previous prepared requests, cloning their complete mutable contents before
comparing the prefix. The fallback estimate also constructs tool envelopes just
to measure their length. [ManageContext](../../../sdk/turn.go) supplies a
window snapshot, and [Compact](../../../sdk/compaction/compaction.go) obtains another
editor snapshot to check whether earlier edits changed the window.

The existing synthetic 1,000-exchange counter benchmark measured about 11.06 MiB
allocated and 1.49 ms elapsed per check, with 8,058 allocations and no network
call. It uses about 3.91 MiB of tool data; its fixture uses JSON string results,
so it is an isolated counter workload, not a validated end-to-end tool run.

After internal sharing, evaluate narrow read-only request comparison/measurement
operations that do not expose mutable buffers. Preserve detection of prompt,
tool, model, message-order, and opaque-prefix changes; message count alone is
insufficient. Avoid adding a public general-purpose history framework. Add an
integrated deterministic compaction case before claiming process-level benefit.

**5. Remote response buffers are a secondary candidate.**

[remote.post](../../../code/brokerclient/client.go) reads the entire bounded body,
unmarshals it, and converts owned wire byte fields to SDK strings. Earlier queue
profiles attribute substantial allocation to `io.ReadAll` and the decoded body
representations. Compare a bounded decoder or a validated content-length-sized
read against the existing path; do not assume a decoder avoids full buffering.
Preserve maximum-size enforcement, chunked/unknown-length bodies, rejection of
trailing JSON, cancellation, response closure, and arbitrary byte preservation.
Malformed or missing content lengths must not cause unbounded allocation.

Current queue-only remote clients peaked below 19.86 MiB, and sparse integrated
clients below 22.05 MiB. This is lower priority than history/request construction.
Existing HTTP transports already reuse connections; replacing clients or adding
connection pools is not a supported optimization finding.

**6. File tools and logging need different measurements.**

The permanent file fixture performs 50 `os.ReadFile` calls against the same
4 KiB file, totaling 204,800 logical bytes. It does not invoke the actual builtin
`read` or `grep` tools, exercise repository traversal, or establish cold-storage
cost. The transcript case writes roughly 284 kB. macOS process disk counters are
unavailable and recorded as null; neither figure is a physical-disk measurement.

Source inspection suggests small candidates worth benchmarking: `grep` converts
each whole file from bytes to a string before matching, and its explicit-file
path opens once to probe, closes, then opens again to search. Byte-oriented line
matching with a copy only for retained matches may remove the whole-file string;
reusing the validated file handle may remove the second open. The `read` tool
already streams skipped content, but builds a temporary byte slice/string for
each selected line and formats line prefixes even for skipped lines. Evaluate
these with actual tool workloads rather than the synthetic file fixture.

Preserve regular-file checks, workspace containment, UTF-8/binary and oversized
file handling, deterministic order, cancellation, partial errors, and output
limits. Do not add a file-content cache: edits must be visible. Streaming `grep`
would also need to preserve whole-file binary rejection, so it is not a trivial
replacement for the current bounded read.

[Transcript writes](../../../sdk/internal/transcript/log.go) use one persistent file and incremental
records, not full-history rewrites. They report write failure before committing
history changes. Buffering across records would delay that failure and visibility,
so it is not a free optimization. Keep synchronous errors; investigate per-record
encoding allocations only if larger transcript workloads make them significant.

**What the tests establish, and what they still need.**

The suite separates fake-core cost from native transport, independently compares
worker/fixture request and byte counts, detects corrupt replay, checks exact
delivery identities and unrelated-agent inactivity, retains outliers, and keeps
profiling/forced GC out of primary results. Those properties make the history and
empty-consume findings actionable. Existing tests must remain as correctness
gates when allocation paths change.

Before judging an optimization, add only its relevant missing workloads:
compaction/callbacks enabled; fixed total content divided into different numbers
of tool results; realistic escaping; large native replay/responses; actual file
tools; and multiple agents concurrently holding serialized requests. The baseline
currently grows large histories only for fake/OpenAI. Fanout model-call counts
vary with batching, so retain that realistic workload but use a controlled batch
for causal comparisons. TLS, real network latency, native keychain access,
credential helpers, and sandbox child processes are outside this baseline.

For CPU attribution, use a separate active-only CPU profile without trace output,
profile-file writes, or forced GC during the sampled interval. Existing diagnostic
CPU profiles include those costs; runtime/syscall percentages cannot be treated
as a clean breakdown of production CPU. Re-run the uninstrumented interleaved
baseline/candidate suite for CPU seconds, RSS, allocations, request counts/bytes,
and per-role I/O. Linux measurements should separate syscall counts, logical
bytes, AOF growth, and actual storage bytes rather than treating them as one metric.

**Additional checks performed for this analysis.**

Existing microbenchmarks were run three times with `-benchtime=200ms -benchmem`,
without race instrumentation, on Go 1.27.3 darwin/arm64, Apple M4. These are current
cost measurements, not before/after improvements. Time is benchmark elapsed time,
not process CPU seconds. Allocation bytes are cumulative per operation, not RSS.

| Existing benchmark | Median time/op | Median allocated bytes/op |
|---|---:|---:|
| History snapshot, 1,000 exchanges | 233 µs | 1,592,451 |
| Window snapshot, 1,000 exchanges | 260 µs | 1,690,756 |
| Hybrid count, 1,000 exchanges | 1.49 ms | 11,599,045 |
| OpenAI generation, one 4 MiB user string | 1.84 ms | 4,347,579 |
| OpenAI generation, fifty 4 KiB tool results | 377 µs | 1,746,926 |

The last two use an in-process deterministic transport, not sockets or real
inference. They have different shapes and sizes, so they are not a controlled
comparison of tool data versus user data. They show why a universal claim that
JSON always allocates ten times its input would be wrong.

Raw microbenchmark output is retained in
[local analysis artifacts](../../../bin/resource-analysis-aLa0Pr). Focused existing
ownership, compaction, provider, HTTP, transcript, file-tool, and resource-fixture
tests passed, as did all 13 resource-accounting Python tests. No production code,
SDK contracts, durability settings, or benchmark thresholds changed.
