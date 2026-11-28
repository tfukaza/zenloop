# Messaging backend evaluation: Phase 1A

> Historical report: the fixed 32 MB RAM target and acceptance gate are retired. Zenloop has no process RAM cap.

The embedded prototype has substantially lower local resource cost. Valkey is a
workable cross-process foundation with low idle CPU, but it is not free enough to
recommend making it mandatory for every local-only application on this evidence.
**Recommend reviewing a hybrid direction: embedded locally, an optional tuned
Valkey adapter for IPC.** This is a recommendation, not a production backend
selection or rollout. A multiplexed process-level reader is a possible follow-up
experiment before ruling out Valkey everywhere.

Subsequent review selected embedded local queues and a small client to shared
ZenGarden/Valkey for IPC. Phase 1B now implements the common API and embedded
inboxes; the relay remains a later phase. The figures below still describe the
original prototypes, not the new production broker. See the
[current hybrid plan](../plans/agent-messaging-plan.md).

All 57 resource trials passed: 19 mode/topology combinations, each repeated three
times. No LLM calls or credentials were used. Prototypes, runnable demo, commands,
limits, and client settings are in the [experimental module](../../experiments/messaging/README.md).
The [machine-readable summary](messaging-backend-evaluation-summary.json) preserves
medians and ranges for every combination, payload, and workload, plus versions
and binary/source fingerprints.

Inspired by **Kaleado's [nqueue](https://github.com/Kaleado/nqueue) and
[nchat](https://github.com/Kaleado/nchat)**. These independent prototypes use the
same publish/peek/callback-consume contract. No production SDK code or dependency
was changed by that experiment, and messaging remains off by default.

## Setup and interpretation

After this experiment, the project set a target below **32 MB total RSS per
Zenloop process** (32,000,000 bytes / 30.52 MiB). These comparative idle prototypes
do not establish compliance for full model/tool workloads. Future acceptance
tests must retain individual process peaks; dividing summed multi-process RSS
provides an average, not a worst-process guarantee. Shared server resources remain
a separate and aggregate cost. In particular, the budget makes a lightweight
local queue and a lean IPC client/relay comparison worth testing before requiring
the current Valkey client in every process.

Measured on native macOS arm64 / Apple M4 with Go 1.27.3, Valkey 9.1.3 built using
the platform allocator and without TLS, and `valkey-go` v1.0.79. Docker's daemon
was unavailable; **these are not container or cross-host measurements**.

Each logical agent is a real idle SDK root session with a model that fails if
called. All modes construct the same sessions. There is no model history or
provider HTTP client, so absolute figures are not comparable to the older
26.7 MiB coding-harness benchmark. Compare backend increments within this study.

The SDK-only baseline omits both the queue and Valkey client. The disabled case
links the optional client but constructs no queue or client. Embedded measurements
use a separate client-free build. Valkey shares one client per process, with a
blocking read per inbox; the default-buffer and tuned profiles have identical
correctness semantics. Tuned means smaller buffers/rings, caching disabled, one
pipeline connection, and a bounded blocking pool. See the
[client's memory documentation](https://github.com/valkey-io/valkey-go#memory-consumption-consideration).

Fresh server per trial, no persistence, no replicas, no GC forcing or scheduler
tuning. Backend order rotates and reverses between repetitions. Payloads have
unique IDs and exact 1 KiB/16 KiB bodies; handlers validate the full body and
per-receiver sequence. Cross-process cases route to the next worker process,
rather than merely running independent local queues.

## Initialized RAM and idle activity

RSS in MiB, medians of three trials, after receivers have entered their idle waits:

| Processes × agents | Mode | Clients | Server | Combined RSS | Client goroutines | Server connections |
| --- | --- | ---: | ---: | ---: | ---: | ---: |
| 1 × 1 | SDK only | 8.98 | — | 8.98 | 1 | 0 |
| 1 × 1 | Adapter linked, disabled | 14.34 | — | 14.34 | 1 | 0 |
| 1 × 1 | Embedded | 9.12 | — | 9.12 | 2 | 0 |
| 1 × 1 | Valkey default buffers | 16.73 | 5.14 | 21.88 | 8 | 3 |
| 1 × 1 | Valkey tuned | 15.28 | 5.05 | 20.36 | 6 | 2 |
| 1 × 8 | Embedded | 9.20 | — | 9.20 | 9 | 0 |
| 1 × 8 | Valkey default buffers | 20.42 | 5.27 | 25.67 | 33 | 12 |
| 1 × 8 | Valkey tuned | 18.72 | 5.17 | 23.89 | 27 | 9 |
| 1 × 32 | SDK only | 8.94 | — | 8.94 | 1 | 0 |
| 1 × 32 | Adapter linked, disabled | 14.36 | — | 14.36 | 1 | 0 |
| 1 × 32 | Embedded | 9.50 | — | 9.50 | 33 | 0 |
| 1 × 32 | Valkey default buffers | 31.56 | 5.83 | 37.30 | 105 | 36 |
| 1 × 32 | Valkey tuned | 21.39 | 5.66 | 27.11 | 99 | 33 |
| 2 × 4 | Valkey default buffers | 37.08 | 5.31 | 42.39 | 42 | 16 |
| 2 × 4 | Valkey tuned | 32.80 | 5.23 | 38.02 | 30 | 10 |
| 8 × 4 | Valkey default buffers | 147.25 | 6.25 | 153.50 | 168 | 64 |
| 8 × 4 | Valkey tuned | 130.88 | 5.80 | 136.69 | 120 | 40 |

Columns are independently aggregated; their medians need not sum exactly. The
combined column is the median of simultaneous client-plus-server samples.
Connections exclude the measurement helper's own transient connection.

At 32 local agents, combined RSS ranges were 9.42–9.69 MiB embedded,
36.48–37.66 MiB default-buffer Valkey, and 26.84–27.41 MiB tuned Valkey. The tuned
profile saved about 10.2 MiB against the default-buffer profile in that topology.
Embedded added about 0.56 MiB above the SDK-only baseline; tuned Valkey added
about 18.17 MiB, including its server.

Linking the optional adapter while disabled added about 5.4 MiB in these small
binaries despite having only one goroutine and zero connections. Production must
keep the adapter in a separately imported package; a nil runtime setting alone
does not eliminate dependency initialization and linked-code cost. The current
production SDK does not import any of this experimental module.

Over each five-second idle window, additional `XREADGROUP` calls were **zero in
every trial**. Queues were waiting, not periodically querying for messages.
At 32 local agents the median client/server CPU time was:

| Mode | Client CPU seconds | Server CPU seconds |
| --- | ---: | ---: |
| Embedded | 0.000044 | 0 |
| Valkey default buffers | 0.005010 | 0.005640 |
| Valkey tuned | 0.004150 | 0.005660 |

Eight tuned client processes together used 0.01520 CPU seconds plus 0.00726 server
CPU seconds over five seconds. This includes server housekeeping and transport
activity; event-driven waiting does not imply literally zero CPU.

## Traffic and backlogs

These are **short-burst**, publish-through-successful-consumption rates, not
sustained network saturation. Throughput stops after the final callback/ACK and
publication completion, before verification, statistics, and JSON responses.
Latency is publish-to-validated-handler, excluding ACK. For multiple processes,
the table uses the maximum worker p95 per trial, then its median across trials.

| Processes × agents | Mode | Body | Messages/s | Validated-handler p95, µs |
| --- | --- | ---: | ---: | ---: |
| 1 × 32 | Embedded | 1 KiB | 143,177 | 123 |
| 1 × 32 | Embedded | 16 KiB | 46,886 | 192 |
| 1 × 32 | Valkey default buffers | 1 KiB | 9,413 | 132 |
| 1 × 32 | Valkey default buffers | 16 KiB | 11,025 | 117 |
| 1 × 32 | Valkey tuned | 1 KiB | 8,645 | 152 |
| 1 × 32 | Valkey tuned | 16 KiB | 11,367 | 112 |
| 2 × 4 | Valkey tuned | 1 KiB | 20,869 | 115 |
| 2 × 4 | Valkey tuned | 16 KiB | 16,626 | 170 |
| 8 × 4 | Valkey tuned | 1 KiB | 32,090 | 345 |
| 8 × 4 | Valkey tuned | 16 KiB | 22,333 | 547 |

The local bursts have 128 messages; multi-process cases have 128 per process.
Some embedded bursts finish in less than one millisecond. Do not extrapolate
these rates to long-running swarms or rank payload sizes from small differences.
Paced workloads use a 1 ms traffic-generation timer, not a message-polling timer;
their complete results and CPU/resource windows are in the summary.

With 128 total pending messages at 32 local agents, combined median RSS was:

| Mode | 1 KiB backlog | 16 KiB backlog |
| --- | ---: | ---: |
| Embedded | 9.98 MiB | 13.84 MiB |
| Valkey default buffers | 38.69 MiB | 49.08 MiB |
| Valkey tuned | 28.28 MiB | 35.34 MiB |

These snapshots include batches already read but blocked in their handler. They
still occupy capacity. Limits cover message count and body bytes, not allocator,
connection, metadata, inspection-copy, or runtime overhead.

Separate warmed depth-one publish/consume allocation benchmarks, three samples
of 100 operations each, exclude payload generation, client construction, and
first script loading. Client background allocations are included:

| Mode | Body | Median bytes/cycle | Allocations/cycle |
| --- | ---: | ---: | ---: |
| Embedded | 1 KiB | 1,488 | 8 |
| Embedded | 16 KiB | 16,848 | 8 |
| Valkey tuned | 1 KiB | 3,833 | 40 |
| Valkey tuned | 16 KiB | 19,193 | 40 |

The default-buffer profile varied substantially: 3,832–17,912 B/cycle for 1 KiB
and 19,193–33,341 B/cycle for 16 KiB, with 40–82 allocations. These are small
single-inbox client allocation samples, not server RAM, swarm allocation rates,
or an optimization acceptance threshold. Timing from this separate allocation
run is not used for throughput conclusions.

## Guarantees, limitations, and next review

Callback errors preserve original pending messages; success removes them.
Cancellation releases blocked readers, and shutdown joins owned consumers. The
shared contract tests also cover byte/count limits independently, concurrent
publishers, batch mutation, namespace isolation, and reopening a Valkey client
with pending messages. Neither implementation provides a transaction with an
external history store. A lost network reply can leave publication or ACK
uncertain; production duplicate handling must be specified before integration.

Valkey Streams was chosen for the experiment because pending state and blocking
reads fit queue consumption. Plain Pub/Sub can lose messages on disconnect and
is not a substitute for this contract. [Streams commands](https://valkey.io/commands/xreadgroup/),
[Pub/Sub delivery semantics](https://redis.io/docs/latest/develop/pubsub/).
Persistence was disabled here; restart durability is a separate deployment
decision, not an automatic consequence of using Streams.

RSS is sampled every 20 ms, and brief peaks can be missed. Summing client/server
RSS can double-count shared pages, especially between multiple Go processes.
macOS compression can also lower RSS. Available host memory at trial starts was
5.23–5.75 GiB, and host-wide cumulative swap-out counters increased about 5.6 MiB
during the run. Other applications remained active. Ranges are recorded; Linux
cgroup/container measurements are still needed for a deployment conclusion.

CPU/resource intervals include harness validation, statistics, and command
handling. Backlog command duration includes verification and is not pure drain
latency. Administrative `INFO` calls occur outside idle CPU windows and naturally
appear in server command counters; they are not worker polling. No tests or builds
were intentionally run alongside the final OS resource measurements.

The [async audit](messaging-async-audit.md) records existing SDK channel-based
waiting and the separate timer-driven terminal demo path. A2A remains a future
interoperability adapter, not the Valkey transport itself. Keeping backend-neutral
message identity and consumption contracts is useful whichever backend wins.

Independent test-design, executable-test, benchmark-design, and implementation
reviews approved the corrected experiment. Final validation passed root race
tests, vet, the vendor build matrix, real-server prototype race tests, both demo
backends, and embedded-only compilation/dependency isolation.

Raw local artifacts are in `bin/messaging-evaluation/native-03/` (ignored):
`results.json`, per-trial logs/results, `metadata.json`, and `allocations.txt`.
Earlier `smoke-*`, `native-01`, and `native-02` directories are exploratory and
excluded. Reproduce aggregates with:

```sh
python3 experiments/messaging/summarize.py bin/messaging-evaluation/native-03 \
  --output docs/messaging-backend-evaluation-summary.json
```

Phase 1A ended at the production-direction review checkpoint. Later implementation
and review status is recorded in the hybrid plan; messaging stays off by default.
