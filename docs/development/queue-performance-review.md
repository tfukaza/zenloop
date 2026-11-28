# Queue performance review

This review covers the embedded broker, remote client, private wire protocol,
Garden storage and notifications, and their SDK delivery integration. Declarative
teams and agent snapshots remain deferred.

## Results

**There is useful headroom in Zenloop's own code.** The embedded changes reduce
CPU work and allocation traffic. Removing nested JSON encoding is a large local
improvement. Whole-process RAM reductions are smaller, and the remote CPU result
is mixed: the primary run regressed, while a separate interleaved control did not
consistently reproduce that regression. No universal remote speedup is claimed.

All **60 primary trials** passed: 6,144 publications, 53,760 exact recipient
observations, and 7,680 explicit empty checks. The
[summary with ranges and build metadata](../sdk/queue-performance-review-summary.json)
retains every case. Three smoke trials, two profiled diagnostics, and eight
supplemental controls are separate from these totals.

### Where the RAM goes

Empty queues in the direct 1 KiB case. RSS is in MiB; each cell is the median of
three trials, baseline → candidate:

| Configuration/process | Empty RSS |
| --- | ---: |
| Bare Valkey | 4.97 → 5.05 |
| Embedded queue worker | 11.05 → 10.88 |
| Remote queue worker | 12.81 → 10.61 |
| Shared Garden service | 13.80 → 11.70 |
| Garden's shared Valkey | 5.42 → 4.12 |

Garden and Valkey are shared service costs, not per-agent costs. The Go worker
includes executable/runtime and measurement code, so its RSS is not an allocation
cost per queue. Valkey's unchanged binary also varies between runs; these observed
RSS differences cannot all be attributed to code changes.

Bare Valkey's empty allocator counter is about **1.13 MiB**, versus roughly
**5 MiB RSS** for the whole process. For 128 queued 16-KiB messages, candidate
allocator memory goes **1.13 → 3.71 → 1.25 MiB** (empty, queued, drained).
Garden's Valkey goes **1.35 → 4.48 → 1.52 MiB**. Garden also retains durable
identities/metadata and stores byte-preserving bodies as base64, which expands
body bytes by about one third. Allocator/runtime pages need not leave RSS as soon
as messages are drained.

The client and Garden processes account for much of the remote footprint. The
queue-only results do not account for LLM context/history, tool outputs, or other
SDK work. In particular, a broker can share one immutable broadcast body while
agent histories retain separately rendered content.

### Peak process RAM

MiB, median baseline → candidate. Client peaks include full-lifetime self/exit
high-water counters; Garden and Valkey peaks are sampled per PID. These peaks
need not occur simultaneously.

| Workload | Client | Garden | Valkey |
| --- | ---: | ---: | ---: |
| Embedded direct 1 KiB | 11.83 → 11.56 | — | — |
| Embedded direct 16 KiB | 16.44 → 16.08 | — | — |
| Embedded fanout 1 KiB | 12.11 → 11.97 | — | — |
| Embedded fanout 16 KiB | 16.22 → 15.53 | — | — |
| Remote direct 1 KiB | 17.95 → 16.86 | 19.50 → 18.42 | 7.06 → 5.95 |
| Remote direct 16 KiB | 19.31 → 18.86 | 20.31 → 19.81 | 11.05 → 11.12 |
| Remote fanout 1 KiB | 19.28 → 17.86 | 20.03 → 18.78 | 7.64 → 6.50 |
| Remote fanout 16 KiB | 19.59 → 19.64 | 21.12 → 20.61 | 10.16 → 10.12 |

Client peaks fell about **1–4% embedded** and **2–7% remote**, except the largest
remote fanout, which rose **0.2%**. These small repeated samples establish neither
a general memory footprint for integrated Zenloop workloads.

### CPU, allocations, and elapsed time

Embedded active CPU medians fell **21–35%** across the four queue-only workloads.
Remote primary results went the other direction. Active CPU below includes fill,
drain, and the 128 explicit empty checks; allocation totals are traffic, not RAM:

| Remote workload | Client CPU ms | Garden CPU ms | Valkey CPU ms | Client allocations MiB |
| --- | ---: | ---: | ---: | ---: |
| Direct 1 KiB | 39.0 → 57.2 | 62.7 → 79.2 | 40.6 → 42.3 | 5.25 → 4.76 |
| Direct 16 KiB | 59.1 → 78.4 | 105.2 → 119.8 | 50.5 → 67.2 | 28.95 → 25.24 |
| Fanout 1 KiB | 56.1 → 100.4 | 104.2 → 164.1 | 91.9 → 145.0 | 16.17 → 15.65 |
| Fanout 16 KiB | 243.7 → 332.8 | 336.3 → 486.8 | 166.9 → 256.6 | 170.28 → 168.24 |

Remote client CPU increased **33–79%**, Garden **14–57%**, and Valkey **4–58%**.
Remote drain time increased **1–12%**; the 128 empty checks increased **0.5–6%**.
All observations remain included.

The increases clustered in the middle of the candidate run. Even unchanged
Valkey `HSET`/`TYPE` operations slowed substantially in the empty-check phase,
which generates no arrival notifications. Build flags, toolchain and dependencies
match. This suggests temporal host/runtime variation, but the cause was not
established. The host was not otherwise controlled.

A separate **eight-trial ABBA** diagnostic interleaved baseline/candidate builds
for direct 16 KiB and fanout 1 KiB. It used zero idle seconds and fresh stores;
it is not a replacement for the primary 12-second-idle comparison. The CPU
regressions did not consistently recur: direct client CPU was
85.65 → 60.16 → 76.53 → 69.96 ms in A-B-B-A order, and fanout client CPU was
69.35 → 54.42 → 59.87 → 58.90 ms. A 548.7-ms candidate publication batch remains
in that diagnostic. The original regressions are unresolved rather than discarded.

For the primitive control, baseline 128 one-KiB publications took **492 ms bare**
and **480 ms through Garden**, with far less CPU time than elapsed time. Candidate
values were **495/489 ms**. This is consistent with synchronous durability being
the main elapsed-time cost of this sequential workload; it is not a traced proof
of disk causality. Removing CPU work does not remove the fsync-before-success
requirement.

Empty reads have different semantics: baseline 128 bare `XRANGE` calls took
**2.2 ms**, versus **960 ms** for remote consumes. The latter produced 384
`EVALSHA`, 512 `HSET`, 256 internal `XRANGE` calls and 147,712 AOF bytes. The empty
shortcut removes the 128 selection-script calls and 256 internal `XRANGE` calls;
the durable begin/abort and response journal remain. Internal Lua command counts
are not network round trips. The bare empty reads write no AOF data.

### Isolated improvements and remaining costs

Five-repeat microbenchmark medians, with setup outside the timed operations:

| Operation | Time before → after | Allocation bytes before → after |
| --- | ---: | ---: |
| Embedded publish + consume, 1 KiB | 1,269 → 1,020 ns | 2,504 → 1,805 |
| Embedded broadcast + all saves, 32 × 1 KiB | 18,640 → 11,821 ns | 33,904 → 14,848 |
| Embedded broadcast + all saves, 32 × 16 KiB | 20,337 → 13,361 ns | 49,264 → 30,208 |
| JSON response encode, 32 × 16 KiB | 692,120 → 199,178 ns | 4,126,723 → 748,669 |
| JSON response decode, 32 × 16 KiB | 1,261,179 → 726,147 ns | 532,457 → 531,135 |

A separate causal test publishes once among 32 registrations sharing a remote
client. Old notification behavior produces **32 delivery checks / 65 HTTP
operations**; targeted behavior produces **1 check / 3 operations**, excluding
one test synchronization listing. The queue-only resource worker does not
consume automatically on notifications, so its matrix does not measure that
avoided scheduling work. Conversely, targeted broadcast notifications can emit
more frames than the old global notice; no blanket fanout improvement is claimed.

Diagnostic allocation profiles identify the remaining remote-client costs:
roughly half the sampled allocation traffic is response buffering in `io.ReadAll`,
about one fifth is decoding base64 body buffers, and about one fifth is converting
them to independently owned SDK strings. Profile sampling totals vary and are
not used as before/after allocation measurements. A bounded response-decoding
change is a concrete next optimization candidate; this review does not establish
its net benefit or justify removing required ownership copies. Pools, retained
empty buffers, and a custom JSON implementation are not supported by this evidence.

## Changes

- Embedded operations pass their underlying context instead of allocating copies
  of operation metadata as context interfaces. Shutdown allocates its wait channel
  only when it actually has admitted work to join.
- Private wire projections use ordinary byte fields for identities. This removes
  nested whole-message JSON encoding/decoding while preserving arbitrary identity
  and body bytes. Strict request decoding remains at the bounded HTTP boundary.
- Garden sends arrival notifications to affected inboxes. Independent stream
  cursors preserve simultaneous subscribers and arrivals during stream setup;
  reconnect still requests a complete local recheck. Transient notification state
  is bounded by live registrations, with no new workers or polling.
- Empty inbox selection avoids a Valkey query. Channel discard avoids a redundant
  scan; non-discard deletion stops at the first unread message. Read responses
  omit metadata already available in Garden's authoritative private state.
- Consumed SDK completion slots are cleared. Completed histories and task/tool
  records remain retained according to their existing contracts.

Queue bodies were already shared across embedded broadcast recipients and stored
once in Garden. Removing the remaining independent message-header snapshots would
break ownership guarantees. No pools, caches, custom JSON encoder, runtime tuning,
new configuration, or weaker durability were introduced.

The greenfield prototype uses wire and store version **1**, without compatibility
paths or migrations.

## Measurement method

Measurements use frozen source snapshots and verified binaries. The prototype
version marker and endpoint prefix were subsequently reset to v1; the original
benchmark artifacts are preserved. Later concurrent SDK-core edits are outside
these snapshots and are not linked into this queue-only worker. The measured
queue implementation is unchanged apart from the version reset. Combined-workspace checks are separate
from resource measurements.

The queue-only worker runs no sessions, model, inference, tools, transcripts, or
retained conversation history. Compare fresh baseline and candidate builds with
identical workloads and defaults:

- Direct: 128 publications to one recipient, bodies of 1 KiB or 16 KiB.
- Broadcast: 64 publications to 32 recipients, the same body sizes. This is
  64 KiB/1 MiB of unique bodies and 2 MiB/32 MiB of logical recipient payloads.
- Twelve seconds of empty idle, then fill, queued snapshot, drain, drained
  snapshot, and 128 explicit empty reads. Those last reads are measurement
  operations, not product polling.
- Three repetitions per case; CPU/allocation profiles are separate diagnostics.
- Bare Valkey: direct Streams `XADD`, bounded `XRANGE`, and `XDEL`, over a persistent
  Unix socket. Garden and bare Valkey both use AOF with `appendfsync always` and
  fsync enabled during rewrites.

Bare Streams are a primitive lower bound, not an equivalent broker. They omit
identities, budgets, authorization, reservation/save/commit, recovery journals,
notifications and callback guarantees. The bare workload runs in the Python
controller; controller CPU/RAM are excluded. Its wall time cannot be subtracted
from Garden's to isolate HTTP or JSON overhead.

Client, Garden, and Valkey are separate PID roles. Current and sampled peak RSS,
client lifetime high-water RSS, CPU deltas, Go allocation totals and heap snapshots,
Valkey allocator counters, command counts, and AOF growth are recorded separately.
Allocation traffic is not resident RAM; Valkey `used_memory` is not RSS. Sampling
can miss short peaks, and summed RSS double-counts shared pages. Both Go worker modes
link both broker adapters, so their process footprint includes that executable.

This is a native macOS queue attribution study covering different workloads from
the integrated Zenloop evaluation. The earlier
[Phase 5 resource limitations](messaging-phase5-resources.md) still apply.

## Reproduction

From the repository root, with the already available Valkey executable and a Python
environment containing the existing measurement dependency `psutil`:

```sh
go build -o bin/queue-probe ./experiments/broker/queue
go -C code/broker build -o ../../bin/zlc-broker ./cli
caffeinate -is experiments/bench/.venv/bin/python experiments/broker/queue_measure.py \
  --worker bin/queue-probe --service bin/zlc-broker \
  --valkey /absolute/path/to/valkey-server \
  --output bin/queue-review/reproduction
```

`caffeinate` is macOS-specific; omit it on Linux. Use a fresh output directory.
Add `--profile` for a separate diagnostic run; profiled runs are excluded from
performance summaries. Raw results, source manifests, exact commands, frozen
sources/binaries and diagnostic profiles are retained under `bin/queue-review/`.

## Review and validation

Independent reviews covered implementation, ownership, lifecycle, decoding,
notification races, and the concrete benchmark design. Regression tests preserve
save-before-acknowledgment, failure retention, byte-exact replay, strict decoding,
channel fences, cancellation, independent notification streams and shutdown joins.
The targeted notification test fails on the baseline and validates actual HTTP
operation counts on the candidate.

Full root and real-Valkey Garden race suites, vet, and build checks passed. Tests
use deterministic inputs and local processes, with no paid provider calls.

Inspired by [Kaleado/nqueue](https://github.com/Kaleado/nqueue) and
[Kaleado/nchat](https://github.com/Kaleado/nchat); independently implemented in Go.
