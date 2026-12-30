# Resource baseline — November 1, 2026

The permanent suite passed **168 of 168 primary trials**: 56 workloads, three
repetitions each. All idle, single-agent history, sparse-message, and queue-only
clients stayed below the **32,000,000-byte RSS target**. Four-agent native-provider
histories, burst/fanout, and large-history growth exceeded it: 54 trials total.
The target is report-only, not a process memory cap.

The main finding is that **history copying matters even without provider JSON**.
The fake-model growth profile attributes about 94% of allocation traffic to
`ToolResult.Clone`. Native request encoding adds considerably more allocation.
This pass adds measurement and diagnostics; it makes no SDK optimizations.

[Run the suite](../../../experiments/broker/RESOURCES.md), inspect the
[baseline data and provenance](resource-baseline-summary.json), or open the
[complete generated tables](../../../bin/resources-baseline-20261101/report.md).

## Environment and workload

Apple M4, 10 logical CPUs, 16 GiB RAM, macOS 26.6.2 arm64, Go 1.27.3,
Python 3.12.13, psutil 7.2.2, Valkey 9.1.3 with libc allocation. No explicit
`GOGC`, `GOMEMLIMIT`, `GOMAXPROCS`, or `GOFLAGS` overrides. The baseline ran
sequentially without concurrent test/build/profile jobs. Each trial used fresh
processes and storage; idle windows lasted 12 seconds. Garden used a private Unix
socket and durable AOF with `appendfsync always`.

All inference was deterministic and local. Native adapter cases used an isolated
HTTP fixture; fake-core cases created no provider HTTP machinery. The worker
binary links all four adapters and the fixture implementation, so its empty
control is not a minimal Go executable. It measures SDK sessions with one small
benchmark tool, not the complete CLI tool catalog, sandbox, or real inference.
Garden, Valkey, fixture, controller, and diagnostic proxy costs remain separate.

## Primary results

Values below are medians of three trials. Peak RSS takes the maximum of the
sampled process peak and its lifetime high-water mark. CPU is the client’s
**ready-to-released interval**, excluding startup and final process exit; phase
samples record startup separately. MiB means 1,048,576 bytes, so the decimal
32 MB target is approximately **30.52 MiB**.

| Workload | Client peak RSS, MiB | Client CPU, seconds | Cumulative allocations, MiB |
|---|---:|---:|---:|
| Empty worker | 15.58 | <0.01 | 0.06 |
| 1 idle remote session | 17.50 | <0.01 | 0.06 |
| 32 idle remote sessions | 20.78 | <0.01 | 0.08 |
| Fake model, 4 agents × 50 tool exchanges | 28.62 | 0.06 | 68.34 |
| OpenAI, 1 agent × 50 exchanges, remote | 26.06 | 0.17 | 134.25 |
| OpenAI, 4 agents × 50 exchanges, disabled | 36.59 | 0.37 | 509.21 |
| OpenAI, 4 agents × 50 exchanges, remote | 31.52 | 0.64 | 528.42 |
| Six isolated messages among 32 agents, remote | 21.89 | 0.01 | 2.26 |
| Fake model, 16 MiB tool content | 130.66 | 0.46 | 4,883.11 |
| OpenAI, 16 MiB tool content | 268.28 | 8.37 | 41,493.40 |

All four providers show the same broad pattern: their four-agent history cases
exceed the target in all three messaging modes. Remote cases happen to have lower
client RSS than disabled cases here, but higher client CPU and separate service
costs. That is not evidence that adding Garden inherently saves memory: delivery
checks change request overlap and allocation/GC timing.

The four-agent native history contains **819,200 raw tool bytes** and **204,800
opaque replay bytes**—about 0.98 MiB combined—plus prompts, envelopes, IDs, and
other metadata. OpenAI sends about **55.66 MiB of request bodies across 400
requests** because each request replays accumulated context. Its 528.42 MiB of
allocation traffic is bytes allocated over time, not simultaneous RAM usage.

At the growth checkpoints, median *current* client RSS was:

| Raw tool content | Fake model RSS, MiB | OpenAI RSS, MiB |
|---|---:|---:|
| 1 MiB, 16 exchanges | 24.08 | 34.47 |
| 4 MiB, 64 exchanges | 45.97 | 83.88 |
| 16 MiB, 256 exchanges | 130.62 | 268.11 |

The largest lifetime peak in the baseline was **280.44 MiB**, in the OpenAI
16 MiB growth case. This workload makes 512 provider requests and sends about
4.10 GiB of request bodies. These growth results are not ordinary idle overhead.

## What the profiles explain

Five additional diagnostic cases ran separately, using the same worker/service
binaries. Their profiles, trace recording, metadata logs, and explicit garbage
collections affect memory and timing; they do not enter the primary tables.

- **Repeated history snapshots:** in fake growth, `ToolResult.Clone` accounts
  for **93.94% of sampled allocated bytes**, roughly 4.5 GiB. The measurement
  checkpoints never call `History()`. This is the SDK’s own snapshot path in
  [agent execution](../../../sdk/agent.go), which prepares an owned history for each
  generation. See the [allocation profile](../../../bin/resources-diagnostics-20261101/analysis/growth-fake-allocations.txt).
- **Two retained tool-result representations:** retained-heap profiles show
  roughly two payload-sized sets of byte slices. Code inspection identifies the
  validated tool output in history and the latest prepared request retained by
  `ModelObservation`. The latter preserves request-specific observations and
  token-counting behavior. This is a candidate for ownership-aware sharing or
  lifetime improvements, not permission to remove snapshot guarantees. See the
  [fake retained heap](../../../bin/resources-diagnostics-20261101/analysis/growth-fake-retained-heap.txt)
  and [OpenAI retained heap](../../../bin/resources-diagnostics-20261101/analysis/growth-openai-retained-heap.txt).
- **Native request construction:** OpenAI growth attributes **49.63% of sampled
  allocated bytes** to byte-slice growth under encoding, **11.19%** directly to
  tool-result cloning, and **22.42% cumulatively** to `ToolResult.Envelope`
  including its nested allocations. These categories mix flat and cumulative
  attribution and must not be added together. The envelope is rebuilt for older
  results on subsequent requests. See the [native allocation profile](../../../bin/resources-diagnostics-20261101/analysis/growth-openai-allocations.txt).

Diagnostic heap checkpoints, in MiB:

| Case | Retained, before forced GC | Retained, after GC | Sessions released, after GC |
|---|---:|---:|---:|
| Fake growth, 16 MiB tool content | 81.83 | 44.71 | 5.84 |
| OpenAI growth, 16 MiB tool content | 155.48 | 45.92 | 5.98 |

This distinguishes reachable state from reclaimable objects and reusable runtime
memory. It is not an exact RSS breakdown: heap profiles sample allocations, RSS
includes more than the Go heap, pools can change across GC cycles, and diagnostic
instrumentation itself consumes memory. The empty diagnostic control retained
about 7.6 MiB of Go heap, further illustrating why these numbers cannot replace
the primary measurements. CPU profiles include diagnostic work and forced GC;
use primary CPU counters for performance comparisons.

## Messaging, storage, and I/O

All **30 idle trials** showed zero changes in model-call, peek, and consume counts.
The 32-session remote client used approximately 0.002 CPU seconds across its
ready-to-released interval, including the 12-second idle window. Heartbeats and
service maintenance are separate from inbox polling.

In the separate four-agent remote history diagnostic, the proxy observed
**1,232 Garden HTTP requests**, including 604 `begin_consume` and 604
`abort_consume` operations, with no delivered messages. Those are active
task/tool-boundary checks plus startup reconciliation, not idle polling. The
single event-stream frame was readiness. These operations are distinct from the
400 provider generation requests and from Valkey’s internal Lua command counts.

For sparse delivery, both embedded and remote modes made exactly six provider
calls. Six agents received one message each; the other 26 made no model calls.
Remote peak RSS was at most **22.05 MiB** in this case. This is the cleaner
comparison for the expected sparse communication use case.

Fanout publishes **557,056 unique body bytes**, delivered as **17,825,792 logical
recipient bytes** across 32 agents. Embedded runs made 81/116/96 provider calls;
remote runs made 960/961/966. Fast local inference and publication timing change
batching, so their memory/CPU differences are whole-workflow costs, not an
isolated estimate of Valkey overhead. Real inference latency would change this
interaction.

Bare Valkey’s sampled idle RSS was **4.84–4.94 MiB**. Its peak during direct queue
work was **5.52–5.59 MiB** for 1 KiB bodies and **8.30–8.41 MiB** for 16 KiB
bodies. Queue-only remote Go clients remained below **19.86 MiB**. These controls
have no SDK histories. In the 32-session idle remote case, Garden and Valkey had
separate median sampled peaks of about **17.34 MiB** and **6.00 MiB**; do not add
individual peaks and call the result a simultaneous system peak.

The deterministic file tool made exactly 50 reads totaling **204,800 logical
bytes**. Transcript runs wrote about **284 kB**. macOS OS-level process I/O byte
counters are unavailable here and remain `null`; these logical/file-size figures
are not disk syscall counts. Linux CI can populate the supported OS counters.

## Candidates for the next optimization pass

1. **Reduce repeated full-history byte copies.** The fake profile isolates this
   cost from provider HTTP. Preserve independently mutable public snapshots and
   frozen request/token-counting semantics when changing internal ownership.
2. **Reduce native envelope and request-buffer rebuilding.** Measure whether an
   improvement reduces both allocation traffic and peak RSS without retaining
   another large representation or weakening replay/JSON correctness.
3. **Avoid unnecessary empty-inbox round trips at active boundaries.** The proxy
   now quantifies the cost. Preserve notification/reconnect, urgency, and durable
   delivery contracts; the baseline does not justify introducing polling.

These are measured investigation targets, not claimed improvements. No runtime
GC tuning, caches, pools, provider rewrites, or SDK behavior changes were made.

## Validation and retained evidence

- Root and Garden race tests, vet, and provider build combinations passed. The
  Python suite discovered 36 tests: 34 passed and two existing Linux/GNU-time
  cases were skipped on macOS. The new Linux manual CI workflow has not run here.
- Independent test-design and implementation reviews completed. A separate raw
  artifact audit recomputed peaks, CPU deltas, allocation counters, logical
  ledgers, traffic equality, delivery identities, and all 54 target exceedances.
- The quick suite passed seven trials; the comparison-command check passed 14
  interleaved trials using the same build. This validates orchestration, not a
  performance improvement. Diagnostics passed ten trials: five primary twins
  and five excluded instrumented runs.
- An early remote smoke failure exposed startup reconciliation crossing the
  idle checkpoint. The worker now waits for that event before reporting ready.
  Its failed row and explicitly skipped follow-up remain in
  [validation artifacts](../../../bin/resources-validation-20261101).

The [primary artifacts](../../../bin/resources-baseline-20261101) retain all raw rows,
stderr, manifests, schedule, and frozen binaries. The
[diagnostic artifacts](../../../bin/resources-diagnostics-20261101) add profiles,
metadata events, execution traces, and proxy counters. The source archive’s
reconstructed digest matches the manifest:
`1d9abca85f5258de383ac050aae59c7b5cfab827530ee13a1938267c47cc95ba`.
Results are local macOS measurements, not cross-platform or other-harness rankings.
