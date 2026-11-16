---
name: write-efficient-go
description: Implement and review performance-sensitive Go paths and investigate regressions in Zenloop, covering allocations, copies, CPU, latency, and I/O. Prefer simple efficient code and measured improvements over speculative optimization machinery.
---

# Write Efficient Go

Apply [write-readable-go's implementation workflow](../write-readable-go/SKILL.md#required-implementation-workflow)
for scope, ownership, and review requirements. Review correctness tests and any
proposed benchmark workloads before optimizing; afterward review both the measured
resource cost and the implementation's readability and minimality.
Efficiency includes the code and state needed to maintain a
solution. Implement the specified behavior with minimal work and machinery;
performance work does not authorize new features or configuration.

## Remove unnecessary work first

Avoid obvious waste during ordinary implementation without requiring a benchmark
for every edit. Check algorithmic growth, repeated scans, serialization, copying,
file access, and network calls before optimizing individual expressions.

Require measurements before adding pools, caches, custom serialization, unsafe
operations, extra concurrency, or runtime tuning. Count synchronization, retained
memory, failure modes, and maintenance cost against any improvement. Do not add
public knobs or speculative infrastructure to support a local optimization.

## Allocations, copies, and retention

- Preallocate slices or maps when sizes are reasonably known. Avoid repeated
  buffer growth, conversions between strings and bytes, and encode/decode cycles
  when a simpler data path preserves the contract. Do not assume a pointer or a
  conversion is cheaper without checking the relevant compiler and workload.
- Trace data ownership before removing copies. Reuse immutable data or privately
  owned working buffers where safe; preserve copies needed for frozen options,
  independent snapshots, concurrency safety, and exact native reasoning replay.
- Watch growing histories: repeatedly rebuilding or copying an accumulated
  transcript can amplify work across turns. Distinguish required request replay
  from avoidable intermediate representations and duplicate serialization.
- Account for live memory as well as allocations. A small subslice can retain a
  large backing array; a deliberate copy may reduce retained memory. Drop stale
  references when their lifetime ends without truncating required history.

Allocation rate contributes to GC CPU cost, while retained memory also matters.
Use the [GC guide](https://go.dev/doc/gc-guide) and
[slice retention explanation](https://go.dev/blog/slices-intro) for the
tradeoffs. Treat `sync.Pool` as a measured reuse mechanism, never durable storage;
its entries may disappear, and short-lived uses may not amortize its overhead.
See the [Pool contract](https://pkg.go.dev/sync#Pool).

## CPU, elapsed time, and I/O

- Distinguish CPU consumption from elapsed time spent waiting for locks, disk,
  network, callbacks, or scheduling. Use CPU/heap profiles for computation and
  allocations, and traces or blocking profiles for waiting. Collect diagnostics
  separately when instrumentation could distort results. See
  [Go diagnostics](https://go.dev/doc/diagnostics).
- Avoid redundant file opens, reads, writes, and metadata queries. Use standard
  buffered I/O or [io.Copy](https://pkg.go.dev/io#Copy) when the existing contract
  permits; avoid full-buffer intermediates just to transfer data. Preserve size
  limits, error behavior, cancellation, and required output capture.
- Reuse HTTP clients and transports rather than constructing connection pools per
  request. Respect adapter ownership of requests and response cleanup, and consume
  and close bodies as the transport contract requires for reuse. Do not introduce
  unbounded draining, retries, batching, or protocol streaming to claim a speedup.
  See the [HTTP client contract](https://pkg.go.dev/net/http#Client).
- Keep concurrency bounded and purposeful. More goroutines can add scheduling,
  contention, and memory cost; preserve tool ordering, cancellation, and cleanup.
  SDK code must not change process-wide GC or scheduler settings as a local fix.

## Measure the relevant workload

Use [deterministic fake LLMs](../maintain-tests/SKILL.md#default-to-deterministic-fake-llms)
to isolate harness cost without paid inference. Use representative history lengths,
payload sizes, tool rounds, and concurrency; distinguish constructor cost from
steady-state work. Local HTTP tests include transport overhead, while fake
`model.Model` tests can isolate core mechanics.

For targeted optimization, compare a baseline and candidate with the same workload,
toolchain, and environment. Use Go benchmarks with `for b.Loop()` and `-benchmem`
or `b.ReportAllocs()` to report time, bytes, and allocations per operation. Keep
unrelated setup outside the timed loop and each iteration's state representative.
Repeat samples; do not use race-instrumented timings as performance measurements.
See [Go benchmark guidance](https://go.dev/blog/testing-b-loop) and
[allocation reporting](https://pkg.go.dev/testing#B.ReportAllocs).

Profile when the bottleneck is unclear. Report the measured benefit, workload,
and tradeoffs rather than asserting that fewer allocations always mean faster
execution. Preserve behavioral tests and ownership guarantees; discard added
complexity when its benefit does not justify its cost. Benchmark requirements
apply to optimization claims and complex techniques, not every ordinary edit.
