# Large-payload optimizations

This pass targets operations that save at least 1 MiB of live memory, cumulative
allocation, or transmitted bytes, or 1 ms of work. Allocation totals are not
retained heap. The tests use deterministic models and local transports; no paid
inference or claims about real-model summary quality are involved.

## Changes

- Byte estimation uses immutable prepared lengths and equality. `ToolResult.DataLen`
  reports exact original input bytes without reconstructing its prepared envelope.
  Tool-call ID normalization shares message storage through `WithToolCalls`.
- Compaction serializes chronological exchange units lazily, includes each tool
  payload once alongside its error/work metadata, and builds bounded fragments.
  Native counting can shrink a fragment, and generation reuses the accepted
  request. Temporary transcript storage is bounded by the largest current unit
  plus the fragment/request; a single enormous unit is still materialized.
  Private fragment scratch storage is reused by sliding unread bytes in place;
  immutable history and requests retained by a model are never overwritten.
  The current unit is read directly from its owned JSON byte slice without an
  additional conversion to a string.
- Provider response blocks freeze native JSON and decode their inspection
  projections together, eliminating intermediate raw-block copies. Raw callback
  bytes never escape their decoder callback. Top-level object maps retain
  exact-case and last-duplicate semantics; ordinary typed envelopes would have
  changed these behaviors. No unsafe code, custom JSON parser, pool, or response
  transport streaming was added.

Public transcript files and native provider replay are unchanged. The private
compaction transcript now contains one quoted raw data field with explicit error,
work, and, for invalid result JSON, provider failure metadata. Raw malformed tool
arguments and results remain inert transcript text.

## Results

All three areas met the acceptance threshold. Values are baseline → candidate.

### Repeated decoding

| Operation | Payload | ms/op | MiB allocated/op |
| --- | ---: | ---: | ---: |
| Complete SDK tool round | 4MiB | 47.773 → 18.448 | 66.417 → 26.983 |
| Complete SDK tool round | 16MiB | 192.056 → 73.840 | 268.357 → 107.685 |
| Full text estimate | 4MiB | 13.022 → <0.001 | 13.425 → <0.001 |
| Full tool estimate | 4MiB | 30.245 → <0.001 | 30.613 → <0.001 |
| Hybrid estimate, new tool result | 4MiB | 30.037 → <0.001 | 30.611 → <0.001 |
| Hybrid estimate, system-prompt comparison | 4MiB | 26.245 → 0.084 | 26.847 → <0.001 |
| Full text estimate | 16MiB | 53.702 → <0.001 | 53.659 → <0.001 |
| Full tool estimate | 16MiB | 122.119 → <0.001 | 122.381 → <0.001 |
| Hybrid estimate, new tool result | 16MiB | 121.359 → <0.001 | 122.379 → <0.001 |
| Hybrid estimate, system-prompt comparison | 16MiB | 103.114 → 0.492 | 107.316 → <0.001 |

These remove reconstruction work, not retained history. The SDK round includes
initial message preparation, so the gain also survives an end-to-end workload.

### Compaction

| History / exchanges / counter | ms/op | MiB allocated/op |
| --- | ---: | ---: |
| 4 MiB / 1 / local | 1,921.405 → 59.761 | 2,634.195 → 96.232 |
| 4 MiB / 1 / native | 3,726.303 → 155.567 | 5,042.939 → 352.702 |
| 4 MiB / 16 / local | 1,609.317 → 60.094 | 2,155.155 → 84.922 |
| 4 MiB / 16 / native | 3,141.325 → 90.570 | 4,239.663 → 170.731 |
| 16 MiB / 1 / local | 27,971.228 → 227.100 | 38,861.397 → 349.380 |
| 16 MiB / 1 / native | 55,713.592 → 623.335 | 76,855.995 → 1,508.470 |
| 16 MiB / 16 / local | 22,957.185 → 233.401 | 31,762.747 → 306.494 |
| 16 MiB / 16 / native | 48,618.480 → 474.829 | 67,921.223 → 987.659 |

The large allocation figures are cumulative churn over complete compaction,
not simultaneous live memory. Fresh-process held-request checkpoints for the
16-exchange workload showed:

| Source history | Additional live heap, MiB | Total held heap, MiB |
| --- | ---: | ---: |
| 4 MiB | 13.338 → 2.641 | 20.238 → 9.546 |
| 16 MiB | 48.880 → 2.704 | 74.160 → 27.984 |

HTTP bytes from actual adapter probes (16 MiB history):

| Exchanges / counter | Summary MiB | Counting MiB | Combined MiB | Summary calls | Counting HTTP calls |
| --- | ---: | ---: | ---: | ---: | ---: |
| 1 / local | 69.143 → 34.560 | 0.000 → 0.000 | 69.143 → 34.560 | 71 → 26 | 0 → 0 |
| 1 / native | 69.234 → 34.649 | 206.310 → 235.310 | 275.544 → 269.959 | 143 → 97 | 284 → 286 |
| 16 / local | 69.140 → 34.572 | 0.000 → 0.000 | 69.140 → 34.572 | 65 → 33 | 0 → 0 |
| 16 / native | 69.242 → 34.633 | 190.422 → 154.013 | 259.663 → 188.646 | 145 → 81 | 273 → 193 |

Summary traffic roughly halves. Counting traffic does **not** always improve:
the single-exchange native case sends more rejected counting candidates. Its
combined traffic still falls, while the many-exchange native case reduces both
counting and summary traffic. No provider-token pricing or real-model latency
claim is inferred from these synthetic requests.

### Response parsing

| Provider / 8 MiB workload | ms/op | MiB allocated/op |
| --- | ---: | ---: |
| openai / opaque | 23.612 → 24.474 | 40.328 → 32.317 |
| openai / visible | 91.104 → 90.191 | 104.543 → 94.856 |
| openai / many | 24.098 → 23.647 | 42.362 → 33.383 |
| anthropic / opaque | 23.766 → 23.366 | 40.326 → 32.316 |
| anthropic / visible | 88.855 → 98.406 | 104.539 → 94.853 |
| anthropic / many | 24.174 → 23.402 | 42.354 → 33.371 |
| google / opaque | 23.671 → 23.367 | 40.329 → 32.318 |
| google / visible | 91.171 → 88.591 | 104.543 → 94.855 |
| google / many | 23.851 → 23.488 | 42.356 → 33.378 |
| inception / opaque | 23.743 → 23.329 | 40.326 → 32.317 |
| inception / visible | 107.063 → 105.720 | 106.227 → 96.540 |
| inception / many | 23.668 → 23.464 | 40.324 → 32.315 |

All four providers save approximately 8 MiB per opaque 8 MiB response; the
1 MiB opaque cases also save slightly over 1 MiB. Visible text expands when
JSON-escaped, so that workload saves about 9.7 MiB at the 8 MiB source size.
Small-response controls stayed around 0.007–0.009 ms. Ignored top-level 8 MiB
fields still allocate about 24.3 MiB; that path was not optimized.

The initial Anthropic visible-text median regressed from 88.855 to 98.406 ms
while allocations fell from 104.539 to 94.853 MiB. This qualifies on allocation
savings under the agreed memory/CPU tradeoff; it is not a universal CPU speedup.
A targeted repeat with five 1-second samples measured 89.392 → 86.944 ms
(baseline range 87.118–90.237 ms; candidate 85.851–88.050 ms), with the same
allocation savings. The initial CPU regression did not reproduce; both runs
are reported rather than selecting the faster result.

Retained response heap after releasing input/model/transport was effectively
unchanged: about 8.02 MiB for opaque payloads and 19.40 MiB for visible text.
Discarded-field probes retained less than 0.03 MiB for every provider. The
response benefit is reduced temporary allocation, not smaller final history.

Profiles identify JSON unquoting and result reconstruction in the old counting
path. Remaining compaction cost includes necessary transcript serialization and
request preparation. Response profiles still show body reading, the top-level
raw-field copy, and final immutable native storage; this change removes the
intermediate native-block copy rather than introducing a new parser.

## Method

Measurements use Go 1.27.3, darwin/arm64, Apple M4. Baseline and candidate benchmarks run
serially with identical timed workloads: five samples at 500 ms, summarized
by medians. Small provider responses are regression controls. CPU/allocation
profiles are collected in separate runs; they also include fixture construction,
so their totals are not benchmark per-operation allocation figures.

`BenchmarkLargePayloadRound` includes source message preparation, session setup,
a complete two-model-call tool round, and session close. Counting benchmarks
exclude immutable fixture preparation. Compaction benchmarks include real SDK
session/context setup, compaction, and cleanup, with immutable history prepared
outside timing. Separate untimed runs send summary and native-count requests
through an actual adapter to count HTTP body bytes and calls. Counter attempts
include unsupported local-count attempts; those transmit zero HTTP bytes.

Response benchmarks include the actual adapter, response-body reading, parsing,
and immutable response construction with deterministic transports. Their source
fixtures are outside timing. The retained-memory probe releases the source
fixture and transport before collecting the response checkpoint.

Memory observations run in fresh processes with two GC cycles per checkpoint.
Compaction holds source history across both checkpoints and keeps the current
summary request live during measurement. These are post-GC live-heap observations,
not peak RSS or allocation totals. Measurement values are not test assertions.
Retained snapshots/requests still keep their original history payloads alive;
this pass reduces temporary work without changing snapshot lifetime guarantees.

## Reproduction

The baseline is snapshot commit `d7dc195`, with the new benchmark test files
overlaid from this change so both versions execute identical workloads.

```sh
go test ./sdk ./sdk/compaction -run '^$' -bench '^BenchmarkLargePayload(Round|Counting)$' -benchmem -benchtime=500ms -count=5
go test ./sdk/compaction -run '^$' -bench '^BenchmarkPayloadCompaction$' -benchmem -benchtime=500ms -count=5
go test ./sdk/provider/internal/conformance -run '^$' -bench '^BenchmarkResponsePayload$' -benchmem -benchtime=500ms -count=5
go test ./sdk/compaction -run '^$' -bench '^BenchmarkPayloadCompactionHeldHeap$/^MiB=16$' -benchtime=1x -count=1
go test ./sdk/provider/internal/conformance -run '^$' -bench '^BenchmarkResponseRetainedMemory$/^openai$/^opaque$/^MiB=8$' -benchtime=1x -count=1
```

Response memory cases are named `provider/mode/MiB=n`, including all four
providers, the `opaque`, `visible`, `many`, and `ignored` modes, and 1 or 8 MiB. All sizes in result tables use binary
MiB; timings use milliseconds, not microseconds.

## Validation and limits

Independent reviews covered test design and implementation, including exact
JSON duplicate/casing semantics, projection-error replay, UTF-8 fragment cuts,
byte-budget rounding, and requests retained across in-place scratch-buffer moves.
The response implementation uses the documented decoder ownership contract;
it does not retain a decoder callback's input slice.

Full tests, race tests, and vet passed. Full validation initially exposed an
unrelated filesystem fixture that concurrently read and overwrote the same file;
the unmodified baseline failed 9 of 10 repetitions because the read tool rejects
files changed during a read. The corrected fixture reads a stable parent-path
file and writes a separate parent-path file, verifies both contents, and passed
all 10 repetitions. Production filesystem behavior was not changed.

Compaction stress workloads use a 256-generation cap and a 262,144-token summary
input ceiling to permit complete before/after measurements. The native-count
fixture returns twice the local byte estimate, deliberately exercising rejected
candidate requests and smaller fragments. These are stress-test settings, not
new application defaults. Wire metrics come from an untimed validated probe
per case; timed operations do not perform that extra HTTP serialization. The
probe is reused across timing samples to avoid repeating expensive untimed work.
Some completed baseline samples preceded that harness-only adjustment; their timed
operation is identical. No incomplete sample from the stopped run is included.
