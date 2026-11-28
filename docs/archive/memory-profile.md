# Where the benchmark's 26.7 MiB goes

Measured October 30, 2026, on Apple M4, macOS 26.6.2, Go 1.27.3 darwin/arm64.
All requests used the arena's local deterministic fake LLM. The initial study
used unchanged production code. A subsequent serializer optimization and its
validation are described below. SDK configuration, dependencies, and the original
benchmark report are unchanged. In the initial-study tables, "current" refers to
the code before that serializer change.

The implemented encoder reduced median peak RSS from **26.6 to 23.6 MiB** for the
tool loop and **83.7 to 50.0 MiB** for the 4 MiB context ramp. Full-run allocated
bytes fell **58%**. See the [implemented change](#implemented-serialization-optimization)
for paired measurements and validation.
The [response-processing follow-up](#response-processing-follow-up) additionally
reduces allocation traffic by about 22% and time by 41–45% for large incoming
reasoning responses. Its process-RAM results are broadly unchanged.

The 26.7 MiB figure is process RSS after 50 tool rounds, including the Go runtime,
provider SDK, HTTP stack, mapped code and libraries, and conversation data. It is
not 26.7 MiB of retained messages. A representative report-era snapshot had
**5.2 MiB of allocated Go heap**; separate post-GC snapshots had **2–3 MiB**.
The largest source of allocation traffic is the OpenAI SDK's JSON serialization.
The initial study identified possible savings; the subsequent paired comparison
below measures the implemented change.

## Reproducing the reported process

The [comparison report](../../experiments/bench/reports/2026-10-30-zenloop-comparison.md) measured
50 turns, one 4 KiB tool result per turn, and 100 OpenAI Responses requests.
The executable still has its recorded SHA-256:

```text
801d1af2823e533774d1931a5076e8df6d09d7b8b0b557c13e749aca72993280
```

Fresh trials used the arena's existing 50 ms process-tree sampler. Values are
medians with ranges across three trials, in MiB; no race instrumentation or
profiling captures ran inside these trials. Each process completed all 50 turns.

| Executable | Initialized RSS | Turn 50 / sampled peak RSS |
|---|---:|---:|
| Original report | 15.2 [15.2–15.3] | 26.7 [26.3–26.9] |
| Same original binary, fresh trials | 15.3 [15.3–15.6] | 26.7 [26.1–27.5] |
| Current code, freshly built | 15.5 [15.3–15.7] | 27.0 [26.6–27.0] |
| Disposable input-preallocation experiment | 15.6 [15.5–15.7] | 26.3 [26.1–26.8] |

The report's binary predates the final context-validation and transcript
optimizations. Those reduced unnecessary work, but these overlapping ranges do
not establish a meaningful RSS change. Fresh baseline trials had at least
5.6 GiB available host memory and zero recorded pageouts.

Historical source was reconstructed using the saved pre-optimization snapshot
plus the schema-snapshot changes already present in the report binary. Its linked
symbol names, types, and sizes match the original; its full binary hash differs.
Historical profiles are supporting evidence, not byte-exact measurements of the
original executable. RSS and OS observations of the original used that exact
executable directly. Current and historical source inputs are frozen separately
in the local artifacts.

## Two views of memory

A direct external probe of the original executable reached **26.5 MiB RSS**.
macOS `footprint` separately reported about **16 MiB physical footprint**:
approximately 12 MiB anonymous allocations, 2.7 MiB platform data segments,
and the remainder in stacks, allocator metadata, page tables, and smaller regions.
It also reported roughly 6.7 MiB of clean code/link-edit pages separately.
These OS measurements use different accounting and are not additive partitions
of RSS. `vmmap` also lists shared-cache pages and reserved virtual regions;
summing its entire resident table greatly overstates this process's own memory.

Within Go, the lighter historical-source diagnostic at turn 50 recorded the
following accounting. It captured statistics and external OS measurements before
serializing history or writing profiles. Figures are rounded MiB.

| Go memory category | MiB | Meaning |
|---|---:|---|
| Allocated heap objects | 5.19 | Live objects plus garbage awaiting collection |
| Unused space within allocated heap spans | 1.33 | Size-class slack / fragmentation |
| Completely free heap awaiting release | 1.18 | Available for reuse by Go |
| Go stack allocation | 0.66 | Goroutine stacks; native stacks are separate |
| GC metadata | 3.12 | Runtime bookkeeping, not conversation content |
| Runtime profiling buckets | 1.38 | Present with Go's default allocation sampling |
| Span/cache metadata | 0.19 | Allocator bookkeeping |
| Other runtime memory | 2.33 | Other runtime-managed structures |
| **Runtime total minus released heap** | **15.37** | A runtime estimate, not process RSS |

Another 7.65 MiB of mapped heap address space was marked released. It is excluded
from the 15.37 MiB estimate. Runtime accounting does not measure all process
memory, and its categories are not exact resident-page counts. The 11.43 MiB
difference between this snapshot's 26.80 MiB RSS and 15.37 MiB runtime estimate
includes mapped code, libraries, native allocations, and accounting differences;
it cannot be labeled entirely as code or entirely as waste. See the
[runtime memory metrics](https://pkg.go.dev/runtime/metrics) and
[Go GC guide](https://go.dev/doc/gc-guide).

The retained conversation at turn 50 contains 200 messages: 12,900 bytes of text,
204,800 bytes of tool results, 1,641 bytes of arguments, and 100 messages with
native replay data, plus their containers and retained run results. The final
serialized request is 238,935 bytes. Large duplicated conversation payloads do
not explain the RSS total. Public history snapshots share immutable strings;
they do not copy every text payload's bytes.

## What profiling found

Temporary Go source overlays added capture points only to the diagnostic
executable. Separate processes captured initialization, turn 10, and turn 50;
each continued through the full 50-turn workload. The session remained strongly
reachable through every capture, including explicit `runtime.KeepAlive`.

The sampled profiles used `GODEBUG=memprofilerate=65536` from process startup.
This changes diagnostic overhead, so their RSS is not a replacement for the
uninstrumented baseline. At turn 50, the natural profiled current process used
28.2 MiB RSS; the statistics-only current process used 26.9 MiB. These are
separate runs, so their difference is an overhead indication, not a calibration.

| Current profiled checkpoint | Allocated heap naturally | After explicit GC, separate run | Cumulative allocation naturally |
|---|---:|---:|---:|
| Initialized | 0.70 MiB | 0.57 MiB | 0.70 MiB |
| Turn 10 | 2.90 MiB | 1.19 MiB | 7.32 MiB |
| Turn 50 | 5.86 MiB | 2.59 MiB | 125.53 MiB |

The current turn-50 allocation profile attributes about **100 MiB, or 80% of
sampled allocation traffic**, to SDK JSON marshaling and its descendants. Its
`Marshal` copies the encoded buffer into a new byte slice, while nested union
marshaling repeats serialization/copying at several levels. Replaying the growing
history on every model request amplifies this work. The historical profile shows
the same approximately 100 MiB serializer cost, around 73% of its larger total.
These are cumulative bytes allocated across the run, not simultaneously retained
RAM. Cumulative call-tree percentages overlap and must not be added together.

Other current flat allocation sites included input-slice construction (7.5 MiB),
reflection allocations (3.8 MiB), HTTP/body-copy buffers, and history snapshots.
The wire capture/metadata helpers were not a dominant allocation site in this
small-response workload; large real reasoning responses need separate evidence.

After GC, the sampled current retained profile included about 1.45 MiB of buffers
allocated through SDK JSON encoding paths. SDK encoder states are pooled, so
reusable serialization buffers can survive a collection alongside immutable
history, schema/type caches, and HTTP connection state. A profile identifies an
allocation site, not the exact object retaining every allocation.

Separate statistics-only current processes recorded 4.21 MiB heap naturally,
2.64 MiB after GC, and 2.76 MiB after `debug.FreeOSMemory`; their RSS values were
26.89, 26.28, and 26.91 MiB. Different pool and GC states explain why these are
not monotonic. Forced collection/release is a diagnostic, not a demonstrated
production optimization. On Darwin, Go uses `MADV_FREE_REUSABLE`; runtime release
accounting does not guarantee an immediate equal drop in RSS. See the
[Darwin runtime implementation](https://go.dev/src/runtime/mem_darwin.go).

## Opportunities, ranked by practicality

1. **Preallocate the provider input slice.** A disposable overlay reserved
   `len(req.Messages)` entries when nonempty, preserving the empty-input case
   and allowing normal growth for multi-item native messages. Its sampled flat
   input-construction allocation fell from about 7.5 to 2.9 MiB across 100 calls.
   Three uninstrumented trials had median RSS 26.3 versus current 27.0 MiB, but
   ranges overlap and the batches were not interleaved: the observed 0.7 MiB
   difference is not a proven saving. This is a small, low-complexity candidate
   for a separately measured production change. At that stage it remained an
   overlay only; preallocation is now part of the replacement encoder below.
2. **Investigate SDK serialization before optimizing more core snapshots.**
   Approximately 100 MiB of allocation traffic offers the largest target.
   A reduction there could lower GC work and transient heap pressure, but does
   not translate directly into a predictable RSS saving. Prefer an SDK-supported
   improvement or narrowly demonstrated change. A custom serializer, replay
   cache, or SDK replacement needs separate justification and protocol tests.
3. **Keep required state.** Actual message content is small in this workload.
   Dropping native replay, signatures, retained runs, or defensive snapshot
   ownership would trade supported behavior for little demonstrated benefit.
   Neither adding more pools nor changing SDK-wide GC settings is justified.

These initial measurements supported a serializer investigation, without
establishing a lower bound on process RSS. Other providers, TLS, long sessions,
and application concurrency were not profiled here.

## Implemented serialization optimization

The OpenAI adapter now builds the supported request body using plain private Go
structs and one standard-library JSON encoding pass. Frozen options enter that
body before encoding. The SDK's generic `Client.Post` sends the resulting bytes
and still handles authentication, HTTP, response decoding, and SDK errors.
Generation/counting share input construction; the duplicate counting client and
generation-to-counting JSON round trip are gone. Assistant replay remains
immutable raw JSON. Other providers and the shared HTTP wrapper are unchanged.

The change adds no public APIs, options, dependencies, caches, pools, or runtime
tuning. It also fixes an independently discovered correctness bug: the SDK's
private encoder serialized standard-library `json.Number` schema values as
strings. The new encoder preserves their numeric type and precision.

Fresh baseline/candidate binaries use frozen copies of the same source tree,
differing only in the OpenAI adapter. Five pairs per scenario alternate which
variant runs first. No instrumentation runs in these RSS/CPU trials. All ten
candidate runs used less sampled peak RAM and CPU than their paired baseline.
Host available memory stayed above 6.2 GiB, with zero recorded pageouts.

| Workload | Baseline peak RSS, median [range] | New peak RSS, median [range] | Median reduction |
|---|---:|---:|---:|
| 50-turn tool loop | 26.64 [26.44–27.17] MiB | 23.56 [23.11–23.89] MiB | 11.6% |
| Context ramp to 4 MiB | 83.73 [75.53–88.97] MiB | 50.00 [48.81–55.80] MiB | 40.3% |

Median sampled CPU fell from 0.168 to 0.107 seconds in the tool loop (36%) and
0.101 to 0.072 seconds in the context ramp (28%). Wall time remains approximately
12.3 and 10.2 seconds because the scenarios include fixed checkpoint pauses.
These measurements describe harness work with fake inference, not live-model
latency or end-to-end task quality.

Separate diagnostic runs captured `runtime.MemStats.TotalAlloc` at turn 50, before
writing profiles: **129,473,968 → 54,183,848 bytes** (123.48 → 51.67 MiB), a
**58.2% reduction** across the complete 100-request tool loop. This exceeds the
25% acceptance target. The SDK's nested request marshaling disappears from the
candidate allocation profile; string quoting and buffer growth in the standard
encoder account for most remaining request-encoding allocation traffic. These
are cumulative allocations, not retained RAM. Profiling overhead is excluded
from the RSS comparison above.

Focused Go benchmarks additionally time **one Generate call with 50 prior seeded
tool rounds**, through the real SDK and a deterministic in-memory transport.
They exclude inference and socket scheduling. Medians of five 300 ms samples:

| Request fixture | Allocated bytes/call, before → after | Time/call, before → after | Allocs/call, before → after |
|---|---:|---:|---:|
| Default options | 1,924,275 → 316,470 (84% fewer) | 434 → 144 µs | 2,029 → 535 |
| 128 KiB reasoning + configured options | 4,891,384 → 508,150 (90% fewer) | 1,209 → 211 µs | 2,118 → 552 |

All 20 paired trials and both diagnostic trials passed independent traffic
validation without errors or warnings. Every tool-loop trial sent 100 model
requests and returned all 50 tool results intact; every context ramp sent 17
requests and preserved all expected history hashes. Tests cover nil/empty/zero
wire shapes, frozen options, counting exclusions, phase/unknown-field/numeric
lexeme replay, the numeric-schema fix, custom endpoints/clients, SDK error
inspection, cancellation, and disabled retries. Broad race tests, vet, CLI tests,
and all build/vendor-isolation checks pass. Independent test and implementation
reviews have no remaining material findings. No paid calls ran.

Local ignored artifacts for this change:

- [Paired RSS/CPU samples and medians](../../bin/openai-serialization-20261030/paired-results/summary.json),
  [traffic validation](../../bin/openai-serialization-20261030/paired-results/validation.json),
  [executable hashes](../../bin/openai-serialization-20261030/paired-results/binaries.json).
- [Full-run allocation comparison](../../bin/openai-serialization-20261030/profiles/allocation-comparison.json),
  [baseline profile](../../bin/openai-serialization-20261030/profiles/tool-loop/zenloop-baseline/alloc_space.txt),
  [candidate profile](../../bin/openai-serialization-20261030/profiles/tool-loop/zenloop-candidate/alloc_space.txt).
- [Focused benchmark samples and medians](../../bin/openai-serialization-20261030/benchmark-summary.json),
  [pre-change numeric-schema failure](../../bin/openai-serialization-20261030/number-regression-before.txt),
  [race-test results](../../bin/openai-serialization-20261030/race-tests.txt).

The [paired-run driver](../../bin/openai-serialization-20261030/run_pairs.py) and
[separate profile driver](../../bin/openai-serialization-20261030/run_profiles.py)
preserve the experiment procedure. An ignored `bin/go.mod` keeps generated source
copies outside normal Go package discovery. Reproduce the focused candidate
benchmark from the checkout with:

```sh
ZENLOOP_LIVE_TESTS=0 go test ./provider/openai -run '^$' \
  -bench BenchmarkOpenAIRequests -benchmem -benchtime=300ms -count=5
```

## Response-processing follow-up

A second bounded pass keeps the request encoder above and reuses the SDK's
response field index for OpenAI diagnostics. It removes the duplicate HTTP body
capture and the separate whole-body metadata, usage-detail, and token-count
parsing passes. Only selected small raw values are parsed, because the SDK accepts
coercions such as numeric strings that the existing diagnostic contract rejects.
Diagnostic strings/JSON bytes own their storage; native assistant replay is
unchanged. The obsolete OpenAI-only shared usage-helper branch is removed.

The change preserves the official SDK, Go 1.26 compatibility, public APIs, and
configuration. No dependency, cache, pool, unsafe code, experimental API, request
streaming, or runtime tuning was added. Claude and Gemini behavior is unchanged.

New incoming-response benchmarks exercise one Generate with a fixed response and
no growing history, including SDK decode, owned native replay, and diagnostics.
This measures a different path from the earlier outgoing-replay benchmark. The
following are medians of five 300 ms samples against a fresh frozen baseline:

| Incoming reasoning bytes | Allocated bytes/call, before → after | Time/call, before → after |
|---|---:|---:|
| 0 | 51,430 → 46,724 (9.2% fewer) | 32.2 → 25.8 µs (19.9% less) |
| 128 KiB | 2,033,827 → 1,580,398 (22.3% fewer) | 762 → 447 µs (41.4% less) |
| 1 MiB | 15,067,972 → 11,770,643 (21.9% fewer) | 5,296 → 2,933 µs (44.6% less) |

The large-response cases exceed the pass's 10% allocation/time improvement
criterion. Existing outgoing-replay benchmarks remain effectively unchanged;
these results do not establish a general end-to-end latency improvement.

**Rejected experiment:** replacing the request encoder with `json.Marshal`
preserved decoded request values but expanded the HTML/code fixture from 35,004
to 58,043 bytes per request (65.8%). Median time rose from 121 to 224 µs and
allocations from 234,461 to 338,811 bytes. Its default HTML escaping outweighs any
buffer simplification. The alternative remains only in an ignored source overlay;
production still uses `Encoder.SetEscapeHTML(false)` with no alternate path.

Five alternating baseline/candidate pairs for each native scenario independently
validated all model requests, tool results, and history hashes. Process metrics
are similar, with overlapping ranges; this pass establishes no dependable
additional RSS reduction or repeatable material RAM/CPU regression:

| Workload | Baseline peak RSS, median [range] | New peak RSS, median [range] | Median CPU, before → after |
|---|---:|---:|---:|
| Tool loop | 24.02 [23.45–24.08] MiB | 23.80 [23.48–24.25] MiB | 0.0982 → 0.0977 s |
| Context ramp | 51.66 [45.05–53.52] MiB | 48.92 [45.30–49.67] MiB | 0.0817 → 0.0797 s |

Two separate diagnostic tool-loop processes recorded 62,404,184 → 56,738,248
cumulative allocated bytes (9.1% fewer). This single profiled pair is supporting
evidence, not the repeated allocation acceptance measurement or an RSS result.
The large-response benchmarks above determine acceptance. The 20 uninstrumented
trials and both diagnostic runs passed traffic validation without warnings.

Tests cover diagnostic precedence/unknown shapes/ownership, absent/null/zero,
invalid strings/booleans/exponents/overflow, exact int64 values, existing negative
detail semantics, configured versus reported models, native replay, and response
body cleanup on success/read failure/malformed JSON/cancellation. Race tests,
vet, CLI tests, and build/vendor-isolation checks pass. Independent test and
implementation reviews found no remaining material issues. All endpoints were
local fakes; no paid calls ran.

Local ignored artifacts: [benchmark samples/medians](../../bin/openai-response-20261030/benchmark-summary.json),
[paired process metrics](../../bin/openai-response-20261030/paired-results/summary.json),
[traffic validation](../../bin/openai-response-20261030/paired-results/validation.json),
[separate allocation capture](../../bin/openai-response-20261030/profiles/allocation-comparison.json),
[profile validation](../../bin/openai-response-20261030/profiles/validation.json),
and [race-test results](../../bin/openai-response-20261030/race-tests.txt).

Reproduce the focused incoming and escape-heavy benchmarks with:

```sh
ZENLOOP_LIVE_TESTS=0 go test ./provider/openai -run '^$' \
  -bench 'BenchmarkOpenAI(Responses|RequestEscaping)$' \
  -benchmem -benchtime=300ms -count=5
```

## Initial-study validation and local artifacts

All **24 study trials** completed 50 turns, 100 model requests, and 50 tool calls
each. The arena's independent traffic validator reported zero errors or warnings,
including complete tool-result replay. Candidate-overlay OpenAI and integration
tests passed with `ZENLOOP_LIVE_TESTS=0`. No live inference or paid API calls ran.
At the end of the initial study, production Go source hashes matched its saved
current-source snapshot. The later serializer change above modifies that adapter.

Raw files are local, ignored under `bin/`, rather than committed benchmark data:

- [Study summary](../../bin/memory-profile-20261030/summary.json),
  [initial study validation](../../bin/memory-profile-20261030/validation.json),
  [version comparison validation](../../bin/memory-profile-20261030/comparison/validation.json),
  [candidate validation](../../bin/memory-profile-20261030/preallocation/validation.json).
- [Current allocation profile](../../bin/memory-profile-20261030/tool-loop/zenloop-50-natural/alloc_space.txt),
  [retained profile](../../bin/memory-profile-20261030/tool-loop/zenloop-50-gc/inuse_space.txt),
  [historical allocation profile](../../bin/memory-profile-20261030/comparison/tool-loop/zenloop-historical-profile-gc/alloc_space.txt).
- [Original binary OS observation](../../bin/memory-profile-20261030/original-os-probe/observations.json),
  [its footprint](../../bin/memory-profile-20261030/original-os-probe/checkpoint50-footprint.txt),
  [source manifests](../../bin/memory-profile-20261030/source-manifest.json).

Inspect the captured profiles with the executable saved alongside them:

```sh
study_dir=bin/memory-profile-20261030
go tool pprof -top -inuse_space \
  "$study_dir/tool-loop/zenloop-50-gc/profile-bench" \
  "$study_dir/tool-loop/zenloop-50-gc/heap.pprof"
go tool pprof -top -alloc_space \
  "$study_dir/tool-loop/zenloop-50-natural/profile-bench" \
  "$study_dir/tool-loop/zenloop-50-natural/heap.pprof"
```

The [one-off driver](../../bin/memory-profile-20261030/profile_memory.py) builds
temporary overlays, runs the real arena, captures `runtime.MemStats` and
`runtime/metrics`, and invokes external `vmmap`/`footprint` before writing
profiles. The [version comparison](../../bin/memory-profile-20261030/extend_study.py)
freezes source inputs and adds lighter captures; the
[preallocation experiment](../../bin/memory-profile-20261030/preallocation_experiment.py)
contains the unmerged candidate. This follows standard
[Go heap/allocation profiling](https://pkg.go.dev/runtime/pprof).

To repeat the primary study, copy its driver into a fresh directory directly
under `bin/`, retaining the original `bin/zenloop-bench` for the baseline:

```sh
mkdir -p bin/memory-profile-rerun
cp bin/memory-profile-20261030/profile_memory.py bin/memory-profile-rerun/
experiments/bench/.venv/bin/python bin/memory-profile-rerun/profile_memory.py
```

This requires the existing bench Python environment and macOS diagnostic tools.
The driver fails if instrumentation anchors change or traffic validation fails.
Profiling produces local files; it adds no permanent runtime hooks or SDK options.

## Direct HTTP adapters (October 30 follow-up)

All four providers now use standard-library HTTP and JSON. The comparison freezes
Zenloop immediately before removing the remaining vendor SDKs, so the OpenAI
baseline already includes the earlier request/response optimizations above.
Claude and Gemini also replace their SDK request builders and response capture;
Mercury is new and has no prior-adapter baseline.

Go 1.27.3 on darwin/arm64, five alternating 200ms samples per case, fake inference:

| Adapter | One Generate with 50 seeded tool rounds: bytes allocated, before → after | Change | Elapsed time, before → after |
| --- | ---: | ---: | ---: |
| OpenAI | 305,505 → 277,154 B | −9.3% | 149.9 → 141.7 µs |
| Claude | 2,223,415 → 302,771 B | −86.4% | 523.5 → 161.7 µs |
| Gemini | 717,419 → 53,524 B | −92.5% | 506.8 → 45.3 µs |

These measure one request with fixed prebuilt history, not 50 complete turns per
iteration. Four-MiB request allocation reductions were 2.7%, 82.7%, and 94.1%
respectively. One-MiB incoming-reasoning response allocation reductions were
62.9%, 58.1%, and 66.8%. No repeatable regression appeared in the measured cases.

Separate fixed-20-call test processes include startup, test runner, fixture
construction, and history seeding. Their median peak RSS was:

| Adapter | 50-round history, before → after | 4 MiB context, before → after |
| --- | ---: | ---: |
| OpenAI | 24.02 → 19.98 MiB | 61.97 → 58.03 MiB |
| Claude | 25.08 → 19.78 MiB | 96.45 → 48.73 MiB |
| Gemini | 22.06 → 18.20 MiB | 90.45 → 48.89 MiB |

OpenAI's 4 MiB RSS ranges overlap; the median alone does not establish a dependable
RAM improvement for that case. These test-process numbers do not replace the
full-harness arena measurements earlier in this document or update competitors'
results. Mercury's absolute benchmarks use local HTTP sockets; the other focused
benchmarks use deterministic RoundTrippers, so they cannot rank providers against
each other.

The unstripped default CLI decreased from 40,688,498 to 11,675,186 bytes (71.3%),
even though the new build includes Mercury. Module-graph entries including the
main module decreased from 92 to 16; CLI imported packages decreased from 348 to
232, while the core's 136 packages stayed unchanged. These graph counts include
test/transitive metadata, rather than indicating 16 runtime dependencies.

See the local ignored [comparison report](../../bin/direct-http-20261030/comparison-report.md),
[per-call results](../../bin/direct-http-20261030/benchmark-summary.json),
[process resources and ranges](../../bin/direct-http-20261030/resource-summary.json),
[separate allocation profiles](../../bin/direct-http-20261030/allocation-profile-summary.json),
and [source provenance](../../bin/direct-http-20261030/source-validation.json).
The artifact directory includes frozen credential-free sources, SHA-256 manifests,
raw logs, binaries, profiles, and reproduction scripts. Performance measurements
made no paid calls; live smoke tests are separate correctness checks.

Final validation passed `go test -race ./...`, `go vet ./...`, the all-provider
CLI tests, and every build-tag/dependency-isolation combination. Independent test
and implementation reviews completed with no unresolved material findings.
Authorized live smoke tests passed for OpenAI, Gemini, and Mercury, including
local tool execution and a follow-up with native history. Claude's preflight
count returned HTTP 400 for insufficient account credit, so no Claude generation
was attempted and its live compatibility remains unverified. There were no
automatic retries or model substitutions. See [live results](../../bin/direct-http-20261030/live-summary.json)
and [sanitized live log](../../bin/direct-http-20261030/live-tests.txt).


## Full arena follow-up after the direct HTTP migration

A fresh five-repeat Zenloop run of startup, tool-loop, and context-ramp passed
all 15 trials with zero independent traffic-validation errors or warnings. This
uses the unchanged arena and native benchmark executable, rather than the focused
provider test processes above. Peak RSS medians were 14.6 MiB at startup,
21.3 MiB for the 50-turn tool loop (20.9–21.7 MiB range), and 50.8 MiB for the
4 MiB context ramp (45.6–51.8 MiB range). Tool-loop CPU was 2.10 ms per turn.

The original same-day comparator report measured Pydantic AI at 83.5 MiB and
Vercel at 8.72 CPU ms per turn, the next lowest RAM and CPU values respectively.
Zenloop therefore uses about one quarter as much of either resource in this
comparison. Competitors were not rerun; their values remain the earlier
three-repeat measurements. The new tool-loop trials had no host pageouts;
one context-ramp trial coincided with 16,384 host-wide pageouts, making its RSS
noisy. This does not establish an improvement over the preceding 48.9 MiB context
median. All results measure fake-inference harness overhead, not coding quality.

See the [updated comparison](../../bin/direct-http-arena-20261030/comparison.md),
[raw Zenloop report](../../bin/direct-http-arena-20261030/results/REPORT.md), and
[traffic validation](../../bin/direct-http-arena-20261030/results/validation.json).
