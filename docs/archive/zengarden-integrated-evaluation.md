# Integrated SDK resource evaluation: Phase 4

> Historical report: the fixed 32 MB RAM target and acceptance gate are retired. Zenloop has no process RAM cap.

All **792 accepted trials passed correctness and data-integrity checks**. The
32,000,000-byte RAM gate failed in **132 macOS trials and 118 Linux trials**.
Idle and one-active-agent histories fit the target; heavier histories, bursts and
fanout can exceed it. The formatter change materially improves one hot path but
does not establish general RAM compliance.

## Results

Both complete platform datasets pass correctness/integrity checks and **fail the 32 MB RAM gate**.
No unconditional per-process RAM-compliance claim is justified.

| Platform | Valid trials | RAM failures | Largest client peak | Full RAM gate |
| --- | ---: | ---: | ---: | --- |
| Native macOS | 396 | 132 | 83,902,464 B (80.02 MiB) | Failed |
| Linux container | 396 | 118 | 84,197,376 B (80.30 MiB) | Failed |

The tables below use MiB. Each cell is the **largest individual client peak** across
all four providers and all three repetitions for that configuration. Bold values
exceed the 30.52 MiB ceiling. Disabled has no broker traffic; its fanout/sparse
values are idle baselines and are omitted here. Every group remains in the
[machine-readable summary](zengarden-integrated-evaluation-summary.json).

### Native macOS

| Workload | Disabled | Embedded | Remote |
| --- | ---: | ---: | ---: |
| Idle1 | 17.05 | 17.09 | 18.39 |
| Idle8 | 18.52 | 18.70 | 18.94 |
| Idle32 | 20.08 | 20.20 | 21.06 |
| History:1active/8 | 25.11 | 25.27 | 25.53 |
| History:4active/8 | **36.20** | **36.77** | 29.38 |
| Transcripts:4active/8 | **36.33** | **37.09** | 29.70 |
| Burst:4active/8 | **34.72** | **52.69** | **40.62** |
| Scale:2×4,1active/process | 25.12 | **31.20** | **31.25** |
| Scale:8×4,1active/process | 26.14 | **32.52** | **32.12** |
| Sparse:8×4 | — | 18.64 | 19.33 |
| Fanout:32subscribers | — | **75.84** | **80.02** |

### Linux container

| Workload | Disabled | Embedded | Remote |
| --- | ---: | ---: | ---: |
| Idle1 | 14.23 | 15.99 | 16.40 |
| Idle8 | 16.61 | 18.06 | 18.55 |
| Idle32 | 18.26 | 16.96 | 19.07 |
| History:1active/8 | 23.26 | 23.29 | 21.89 |
| History:4active/8 | **39.95** | **38.98** | 28.25 |
| Transcripts:4active/8 | **37.55** | **37.76** | 30.33 |
| Burst:4active/8 | **38.05** | **59.41** | **44.25** |
| Scale:2×4,1active/process | 23.51 | **32.70** | 29.79 |
| Scale:8×4,1active/process | 22.49 | **31.84** | 30.41 |
| Sparse:8×4 | — | 16.70 | 18.92 |
| Fanout:32subscribers | — | **77.82** | **80.30** |

The four-active-agent history workload can exceed the target even with messaging
disabled. Remote runs can show lower peaks because durable boundary operations pace
requests differently; they also use different batching. That is not evidence that
RPC serialization intrinsically consumes less memory.

### Formatter comparison

OpenAI, native macOS, three fresh trials per row. Values are medians of client
lifetime peak RSS; public workloads, provider and backend settings are held fixed.
Message batching and additional completion-request counts remain timing-dependent.

| Workload | Before (MiB) | After (MiB) | Observed reduction |
| --- | ---: | ---: | ---: |
| embedded fanout | 104.97 | 73.77 | 29.7% |
| remote fanout | 77.84 | 77.58 | 0.3% |
| embedded burst | 49.94 | 47.75 | 4.4% |
| remote burst | 40.02 | 37.89 | 5.3% |

The post-change burst allocation profile still attributes roughly 81.5% of
cumulative allocation bytes to JSON request encoding, with further cost in tool
result envelopes and history snapshots. These overlapping allocation-profile
percentages are **not a decomposition of resident RAM**. Retained context, request
buffers, runtime/GC slack, stacks and mapped code all contribute to RSS.

### Latency, idle work and shared resources

Twelve sparse remote trials per platform (four providers × three repetitions),
72 publications each. These maxima are observations, not latency SLOs or percentiles.

| Platform | Maximum durable publication | Maximum observed delivery into provider input |
| --- | ---: | ---: |
| macOS | 6.452 ms | 33.409 ms |
| Linux | 11.676 ms | 24.695 ms |

All 108 dedicated idle trials per platform retained unchanged queue-read counters.
For the twelve 32-agent remote idle trials, native client CPU had a median of
0.887 ms and maximum of 1.253 ms over twelve seconds. Linux counters had a median
of zero ticks and maximum of 10 ms; their coarse resolution does not establish
zero CPU cost. Heartbeats are liveness operations, not message polling.

Active task boundaries do perform queue reads even without arrivals. For example,
the first OpenAI remote one-active-agent history trial added 150 Consume checks
and 1,102 Peek calls during fifty exchanges, despite no published messages. Broad
wakeups and durable empty reads are a remaining CPU/I/O optimization candidate;
this phase does not add a cache or change notification/lifecycle contracts.

Shared resources below are the largest sampled values across the twelve remote
8-process × 4-agent scale trials on each platform. Service, Valkey and deployment
maxima can occur in different trials/instants; only the deployment column uses
simultaneous sampled sums. SDK client peaks remain individual measurements.

| Platform | ZenGarden | Valkey | Deployment peak, excluding fixture/measurement launchers |
| --- | ---: | ---: | ---: |
| macOS | 23.75 MiB | 15.72 MiB | 282.12 MiB |
| Linux | 19.99 MiB | 13.06 MiB | 224.83 MiB |

Each platform completed 36 AOF rewrites, 41,400 tool invocations, 23,184
publications and 70,800 verified delivery observations. Native generated 97,183
provider requests; Linux generated 97,100 because broker-input batching varies.
The SDK still has no Valkey client dependency; GNU time and the fixture are
measurement tooling only.

Raw startup `rewrite_children_peak_rss` can include Valkey before its PID is
classified. It must not be interpreted as AOF-child memory; only active rewrite
windows can inform that cost, and short-lived rewrite children can escape sampling.

## What is measured

The [Phase 4 contract](agent-messaging-plan/04-integrated-resource-gate.md) exercises
real SDK sessions, all four provider adapters, deterministic tools and actual broker
delivery into retained conversations. No inference or real API credentials are used.
Every logical agent is a root of its own SDK session; this is a multi-session
process workload, not a declarative-team or coding-CLI benchmark.

Each platform has 132 configurations repeated three times: four providers × three
backends × eleven profiles. The profiles cover 1/8/32 idle agents, one/four active
agents among eight, disk transcripts, direct bursts, two/eight processes, sparse
delivery and 32-subscriber channel fanout. Each active agent completes fifty
prompt/tool/completion exchanges with 4096-byte tool output and 1024 bytes of
native replay per tool-calling response. Fifty exchanges require 100 ordinary
generation requests; broker input can cause additional completion requests.

The separate HTTP fixture checks each agent's complete native input prefix,
reasoning/replay blocks, precise numbers, unknown fields, tool results and incoming
message identities. All histories remain retained. Mercury's opaque assistant
field represents native replay, not a claim of thought-signature support.

Bursts queue both 1 KiB and 16 KiB bodies behind the first blocked tools, with
sixteen urgent and sixteen normal messages per size per active recipient. Fanout
publishes 32 messages of each size to 32 session-bound subscribers. That fanout
alone represents **17 MiB of raw message bodies across conversations**, before
headers, native replies, runtime overhead or request construction. Queued broker
body sharing does not imply shared formatted SDK histories or request buffers.

Embedded brokers are local to each process; remote scale cases cross processes.
Disabled cases retain no broker traffic. Admission capacity limits are not binding in these
workloads. Remote reads retain their service default 256 KiB byte cap, while the
SDK requests up to 32 messages/4 MiB; embedded batches use those caller budgets.
Different batching can change the number of completion requests. Cross-backend
results describe these configurations rather than isolated transport overhead.

## Focused optimization

The sole SDK production change replaces repeated delivery-string concatenation
with one pre-sized `strings.Builder`. The complete rendered byte budget is checked
before allocation. Header formatting, body bytes, history insertion and
consume-after-save semantics remain unchanged. Over-budget formatting retains the
queued message and existing history. No public API or compatibility path is added.

The baseline 32-subscriber fanout allocation profile attributed about 63% of
allocated bytes directly to the old formatter. The 32 × 16 KiB microbenchmark
fell from approximately 9.51 MB and 205–208 allocations per batch to 0.533 MB and
one allocation: **about 94.4% fewer allocated bytes**. Three timing samples showed
about an eightfold median improvement; this is a formatting microbenchmark, not
an end-to-end speed claim.

Separate JSON experiments found no worthwhile standard-library cutover.
`json.Marshal` saved about 1–2% allocation bytes on Go 1.27, with no meaningful
concurrent-workload speed advantage; savings were negligible on Go 1.26. Its
default HTML escaping substantially increased wire bytes and encoding cost for
HTML-heavy content. The existing standard encoder with HTML escaping disabled
remains. No custom serializer, cache, pool, GC tuning or request-streaming machinery
was added.

## Measurement integrity

The client ceiling is **32,000,000 bytes (30.52 MiB)**. A trial uses the largest
individual client's sampled or OS high-water RSS, including startup and shutdown.
Every repetition must fit; averages never establish compliance. Invalid workloads
invalidate the dataset and are excluded from performance distributions.

macOS uses worker self-reported RSS, 20 ms samples and parent `wait4` exit usage.
Linux's `getrusage` retains pre-exec resource usage, which can include the Python
controller's address space. Direct `posix_spawn` did not remove that artifact.
The Linux runner therefore launches each worker through GNU time: its small image
forks the actual Go child, whose full-lifetime usage is measured through exit.
Experiments with a 64 MiB inflated Python controller verified that Go self-HWM and
GNU time's child exit HWM match, while the wrapper's inherited counter remains
large. The latter is retained as launcher evidence, never charged to the SDK.

The actual Go child PID is sampled separately. The roughly 1.2 MB GNU time helper
is measurement overhead, excluded from SDK/runtime deployment totals and included
in the with-fixture instrumentation total. Linux child discovery follows readiness;
early construction peaks remain covered by self/exit high-water counters. A missing
or invalid GNU time result fails the trial without a fallback counter.

Process-group leaders remain unreaped until all group signals finish, preventing
PID reuse from redirecting cleanup. The sampler verifies process creation times.
Clock discontinuities over two seconds invalidate measurements. Long commands use
a command-scoped macOS sleep assertion; no display assertion or persistent power
setting is changed.

The original native collection encountered two confirmed host sleeps. A 36-second
sleep invalidated trial 98's timing, and a 105-second sleep caused the correctly
unchanged 60-second client lease to expire in trial 124. Both source records remain
preserved. An independent reviewer audited 123 unaffected trials for reuse,
including all their RAM failures; excluded and missing case/repetition keys were
measured again. Provenance includes original result hashes and exclusions. Nine
initial continuation trials were also conservatively replaced after brief test
activity may have overlapped collection. All nine were replaced irrespective of
RAM outcome, with originals and both hashes preserved.

## Reproduction and limits

See the [runner, small demo and container commands](../../garden/README.md#integrated-sdk-resource-gate).
Raw trial directories include metadata, stderr, resource counters, publication
receipts, provider observations and per-process exit peaks. Profiles are collected
separately. No forced collection, history truncation or relaxed fsync mode is used.

These are frozen Phase 4 binaries, identified by their hashes. Optional features
developed concurrently afterward are not part of this snapshot. All workers link
four adapters, remote messaging and diagnostic/control code. Constructor fixture
registration and validation overhead are included in client resources. This is
not the smallest possible application binary or a guarantee for arbitrary inputs.

The Linux environment is a container inside Docker Desktop on the same arm64 Mac,
with cross-compiled CGO-disabled binaries. Native macOS uses the native toolchain.
Platform results are independent gates, not an isolated OS speed comparison.
Transcripts and Valkey data use each environment's temporary filesystem.

Twenty-millisecond samples can miss peaks and short rewrite children. OS client
high-water counters supplement those samples; missed shared-child samples do not
mean zero cost. Summed RSS double-counts shared pages. Container memory includes
driver, helper and page-cache costs and is distinct from client RSS. Unavailable
counters, including CPU snapshots after process exit, remain absent/null.

Delivery latency ends when the fixture first accepts a provider request containing
the message, including request decoding and validation. Publication latency ends
at durable admission. Six sparse publications per trial do not justify tail
percentile claims. Scripted fixtures measure mechanics and resource cost; they do
not establish model quality or live-provider API compatibility.

## Validation and review

The implementation follows independently reviewed concrete tests and a separate
implementation review. The final raw datasets and provenance were independently
audited across all 792 accepted records, including failed RAM outcomes.

- Full repository race tests and vet passed. Build combinations, provider/runtime
  adapter isolation and the all-provider CLI tests passed.
- The nested module's real-Valkey race suite passed, along with probe race
  repetitions and vet. Linux containers passed real-Valkey integration, all native
  fixture/worker tests and SDK formatting/delivery boundary checks.
- Python validation passed on macOS (18 passed, two Linux-only skipped) and Linux
  (all 20 passed). It covers strict RSS thresholds, complete matrix/phase evidence,
  runtime-environment eligibility, safe PID cleanup, clock gaps and inherited-RSS
  isolation.

Default-runtime gate eligibility requires explicit unset `GOGC`, `GOMEMLIMIT` and
`GOMAXPROCS`, the complete matrix, fifty exchanges, at least twelve idle seconds,
three repetitions and no profiling. A short, filtered or tuned run can provide
valid observations but cannot claim full-gate compliance.

The [machine-readable summary](zengarden-integrated-evaluation-summary.json) includes
all group distributions, frozen binary hashes, comparison samples and provenance.
Raw records, profiles, experiments and binaries are retained under ignored local
`bin/zengarden-evaluation/`, `bin/phase4-json-experiment/` and
`bin/linux-spawn-experiment/`. The earlier Phase 3 reports remain historical.

The resource gate is implemented and evaluated. Its RAM acceptance condition is
**not met**. Further work should use these profiles and explicit workload budgets;
it must preserve native reasoning replay, history ownership and durability.
Messaging tools, declarative teams, A2A and client-process restoration remain
separate design work.
