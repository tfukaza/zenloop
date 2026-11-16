---
layout: ../../layouts/Docs.astro
title: "Shared storage"
---

# Shared storage


## Shared history and HTTP storage

Message text and outgoing provider requests share immutable string storage. A
message retains a prepared text value; the request retains references to its JSON
spans alongside small encoded metadata segments. No contiguous copy of the whole
request is built. This applies to OpenAI, Anthropic, Gemini, and Mercury adapters,
including token counting where supported.

Plain valid UTF-8 borrows the original string. Escaped text is encoded once at
message construction and retains only that quoted representation. Canonical tool
results similarly retain a prepared envelope. Native JSON is borrowed byte for
byte. Public text and tool-data inspection still returns the original values,
with decoding/allocation on demand for prepared escaped values. Invalid UTF-8 and
noncanonical tool data keep compatibility representations to preserve exact
inspection behavior.

This removes full-body serialization and duplicate retained payloads, not every
CPU operation or network copy. Preparing a message scans/escapes it once; each
request still builds metadata and its reader copies spans into bounded transport
buffers. Standard HTTP/TLS transmission still has its own buffers. Readers have
independent positions, exact ContentLength, and replay through GetBody. There is
no unsafe pointer conversion, shared mutable arena, or global buffer pool.

## Measurements

Measured November 1, 2026 on Apple M4, darwin/arm64, Go 1.27.3. Baseline is source
snapshot `165636a`, before this feature. Baseline and candidate use identical
fixtures and deterministic responses, without paid inference. Times and allocated
bytes are medians of three 200 ms benchmark samples, run serially. MB means
1,000,000 bytes; MiB means 1,048,576 bytes. These are local harness measurements,
not predictions of provider latency.

### Live heap

Each case runs in a fresh process. The transport pauses after the real OpenAI
adapter builds the request, while history and the HTTP body are both alive. Two
GCs precede each HeapAlloc checkpoint; values subtract the empty baseline. These
are retained live-heap checkpoints, not peak allocation or process RSS. The caller
releases the source text unless stated otherwise.

| History workload | History alone, before → after (MiB) | History + request, before → after (MiB) | Request increment, before → after (MiB) |
| --- | ---: | ---: | ---: |
| Plain text, 16 MiB | 16.011 → 16.006 | 32.024 → 16.010 | 16.013 → 0.004 |
| Escaped text, 4 MiB | 4.016 → 4.821 | 8.826 → 4.831 | 4.809 → 0.010 |
| 50 tool rounds | 0.271 → 0.311 | 0.547 → 0.335 | 0.276 → 0.024 |
| 500 tool rounds | 2.663 → 2.977 | 5.288 → 3.118 | 2.625 → 0.141 |

The tool cases use roughly 4 KiB of source text per result. The escaped-text
fixture repeats newlines, tabs, quotes, backslashes, and Chinese characters.
Escaping expands retained text: idle history is sometimes larger even though
in-flight memory is substantially smaller. When the caller deliberately keeps the
original escaped source alive, candidate history plus request is about 8.81 MiB;
sharing cannot reclaim a separate caller-owned source.

A separate test drives an actual SDK Session through Start, Generate, completion,
and WaitIdle, retaining the task and session. It raises only the test's queue byte
limit to admit the 16 MiB message. This includes SDK task/history ownership:

| Session input | In-flight heap, before → after (MiB) | Idle heap, before → after (MiB) |
| --- | ---: | ---: |
| Plain text, 16 MiB | 32.026 → 16.012 | 16.017 → 16.010 |
| Escaped text, 4 MiB | 8.828 → 4.827 | 4.027 → 4.826 |

Old snapshots and in-flight requests retain their referenced storage until released.
There is no automatic compaction or history truncation in this change.

### Time and allocation

Generate benchmarks use a real adapter and a deterministic transport that drains
through Read (without a WriterTo shortcut). The fixtures are prepared before the
timer. An untimed request first checks decoded content and ContentLength. Therefore
these rows measure repeated requests, excluding initial history preparation.

| OpenAI workload | ms/op, before → after | MB allocated/op, before → after |
| --- | ---: | ---: |
| Plain text, 16 MiB | 7.974 → 0.278 | 17.357 → 0.011 |
| Escaped text, 4 MiB | 5.090 → 0.089 | 5.760 → 0.011 |
| 50 tool rounds | 0.771 → 0.159 | 2.183 → 0.329 |
| 500 tool rounds | 6.917 → 1.558 | 22.967 → 3.187 |
| SDK session, 25 tasks / 50 model calls | 36.628 → 24.634 | 58.797 → 36.404 |

The session benchmark includes per-turn history construction, tool execution,
request creation, deterministic server-side JSON decoding, and session cleanup.
Only model/transport setup and source fixtures are outside timing. It is distinct
from the prepared-history Generate benchmark.

Admission is measured separately with the input string already constructed and
a retained message sink. This includes the new one-time scan/encoding; it does
not call text inspection inside the timed loop. The old constructor merely stored
the string, so its admission cost was negligible:

| Message construction | ms/op, before → after | Bytes allocated/op, before → after |
| --- | ---: | ---: |
| Plain text, 16 MiB | 0.000022 → 14.452 | 176 → 208 |
| Escaped text, 4 MiB | 0.000026 → 6.091 | 176 → 6,249,859 |

For a single large message sent only once, admission can outweigh the faster
request construction. Repeated requests reuse the prepared bytes. The memory
benefit applies even to the first request, once construction temporaries are
reclaimed. Admission allocations are not retained-history size.

The segmented encoder uses more small metadata allocations: for example, 500 tool
rounds went from about 10,571 to 43,602 allocations per request while reducing total
allocated bytes from 22.97 MB to 3.19 MB. Small-history regressions are visible in
the existing provider benchmarks:

| Existing provider workload | ms/op, before → after | MB allocated/op, before → after |
| --- | ---: | ---: |
| OpenAI, 4 MiB context | 1.838 → 0.068 | 4.308 → 0.011 |
| Anthropic, short | 0.0065 → 0.0089 | 0.0072 → 0.0136 |
| Anthropic, history50 | 0.361 → 0.258 | 1.215 → 0.486 |
| Anthropic, 4 MiB context | 1.872 → 0.076 | 4.479 → 0.014 |
| Gemini, short | 0.0072 → 0.0095 | 0.0074 → 0.0135 |
| Gemini, history50 | 0.060 → 0.198 | 0.116 → 0.395 |
| Gemini, 4 MiB context | 1.864 → 0.078 | 4.278 → 0.013 |
| Mercury, short | 0.040 → 0.043 | 0.013 → 0.017 |
| Mercury, history50 | 0.078 → 0.112 | 0.081 → 0.147 |
| Mercury, 4 MiB context | 2.805 → 0.525 | 6.498 → 0.051 |

Mercury's existing benchmark uses a local HTTP server; the others use fake
transports. Compare before/after within each row, not latency across providers.

## Reproduce and validate

Run the same benchmark test file against baseline and candidate, serially:

```sh
go test ./sdk/provider/openai -run '^$' -bench '^BenchmarkSharedStorage' -benchmem -benchtime=200ms -count=3
go test ./sdk/provider/openai ./sdk/provider/anthropic ./sdk/provider/google ./sdk/provider/inception -run '^$' -bench 'Context4MiB|HTTP/(short|history50|context4MiB)' -benchmem -benchtime=200ms -count=3
ZENLOOP_STORAGE_MEMORY=plain16MiB go test ./sdk/provider/openai -run '^TestSharedStorageLiveMemory$' -count=1 -v
ZENLOOP_STORAGE_SESSION_MEMORY=plain16MiB go test ./sdk/provider/openai -run '^TestSharedStorageSessionMemory$' -count=1 -v
```

Adapter memory workloads also include `escaped4MiB`, `tools50`, and `tools500`.
Session memory supports `plain16MiB` and `escaped4MiB`. Add
`ZENLOOP_STORAGE_RETAIN_SOURCE=1` to adapter memory tests to keep the caller's input.
Memory checks are opt-in observations; normal tests do not assert GC-dependent
byte totals.

Behavioral tests verify borrowed payload storage, exact text and native JSON,
mutation isolation, canonical/noncanonical tool data, cross-provider histories,
repeated generation, token counting, partial reads, independent replay readers,
307/308 redirects, cancellation, and concurrent Read/Close. Validation includes
`go test ./...`, `go test -race ./...`, and `go vet ./...`.

