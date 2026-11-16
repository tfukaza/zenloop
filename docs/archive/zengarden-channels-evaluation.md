# ZenGarden Phase 3B resource evaluation

> Historical report: the fixed 32 MB RAM target and acceptance gate are retired. Zenloop has no process RAM cap.

All **75 trials passed**, retaining fsync-before-success durability. The largest
sampled client RSS was **22,708,224 bytes (21.66 MiB)**. Startup was sampled
separately; its largest observed client value was 17.66 MiB. These remain below
32,000,000 bytes for this probe, not a guarantee for full provider/tool histories.

The key result is shared storage: **32 broadcasts stored 32 bodies at every fanout**.
At 32 subscribers, 32 broadcasts of 16 KiB represent 16 MiB of logical pending deliveries,
but retain 512 KiB of raw body content. Recipient references and metadata add storage;
the body itself is not duplicated in delivery streams or recovery journals.

## Workload and reproduction

Native macOS 26.6.2 / Apple M4 arm64, Go 1.27.3, Valkey 9.1.3 using the platform
allocator. No inference, credentials, forced GC, race instrumentation or concurrent
phase test/build work during measurements. All cases use the same frozen binaries.

- 45 original direct cases: five topologies × disabled/embedded/remote × three
repetitions, 128 messages per client at 1 KiB then 16 KiB.
- 24 channel cases: embedded with 1/8/32 subscribers in one process; remote with
1/8/32 subscribers in one process plus 2×4 and 8×4 processes/agents. Each body size
uses 32 broadcasts, followed by validated consumption by every subscriber.
- 3 sparse cases: 8×4 remote, one 16 KiB broadcast every five seconds for thirty seconds,
six publications and 192 deliveries per case.
- 3 twelve-second 8×4 idle/heartbeat cases, followed by the direct workload.

Channel cases inspect shared body counts/bytes, issue Peek from each client to
exercise recovery pins, and complete an AOF rewrite while delivery references and
pins remain. They then drain every recipient and verify no payload bodies remain.
All 66 completed rewrites succeeded, including 30 with pending channel backlogs/pins.

Reproduce with the [runner instructions](../../garden/README.md#check-and-measure).
The [machine-readable summary](zengarden-channels-evaluation-summary.json) contains
all group distributions and binary hashes. Raw results, frozen executables and
metadata are in ignored local directory
`bin/zengarden-evaluation/phase3b-native-01/`. Smoke data is excluded. The
[Phase 3A report](zengarden-evaluation.md) remains historical; it did not sample
startup and used the previous direct-body storage representation.

All probe modes link the remote client. Disabled is adapter-linked disabled, not
an SDK-only binary. Identical idle SDK sessions sit beside raw inboxes; messaging
is not bound to those sessions. Fake-model integration tests separately verify
real SDK delivery/history behavior without inference.

## Client RAM and shared cost

MiB, medians of three trials. Multi-process rows take the **worst individual
client per trial**, not aggregate RSS divided by client count. Startup observation
includes channel membership setup. Active peaks cover workload and rewrites.

| Channel topology | Embedded ready/active | Remote ready/startup | Remote active peak | Remote maximum across trials |
| --- | ---: | ---: | ---: | ---: |
|1×1|14.28 /16.64|15.73|19.98|20.08|
|1×8|14.41 /16.88|15.94|20.59|20.77|
|1×32|14.73 /17.41|17.55|21.45|21.66|
|2×4|—|15.89|20.02|20.92|
|8×4|—|15.83|20.77|21.00|

Sampled readiness and startup medians coincide here; this is an observation of
20 ms sampling, not proof that construction has no transient peak. The sparse
8×4 clients peaked at 19.45 MiB across all repetitions.

The same-run direct comparison retained approximately 14.23–14.52 MiB for disabled
clients at readiness versus 15.61–16.16 MiB remote. Direct remote active medians were
20.09–21.22 MiB. The new channel workloads do not introduce a large per-client RAM
increase in these cases; comparisons with older runs also include unrelated SDK
changes, so they are not isolated attribution of every byte to Phase 3B.

Shared ZenGarden/Valkey costs remain separate:

| Remote channel topology | ZenGarden ready/peak | Valkey ready/peak | Simultaneous deployment peak |
| --- | ---: | ---: | ---: |
|1×1|13.81 /19.92|5.33 /9.81|49.78|
|1×8|13.78 /20.67|5.42 /10.34|51.67|
|1×32|14.89 /21.31|5.80 /11.34|53.91|
|2×4|14.38 /20.59|5.47 /10.36|70.70|
|8×4|17.33 /22.78|5.88 /10.97|194.72|

Component peaks occur independently; adding them does not reconstruct simultaneous
peak. Deployment RSS sums can double-count shared physical pages. Short AOF rewrite
children were not captured by 20 ms sampling; zero recorded child RSS means unobserved,
not zero memory. The overlap workload exercises bounded pending data; it does not
establish rewrite cost at every possible configured backlog.

Remote client connection snapshots remained 2–3 Unix connections, independent of
agent/channel count. ZenGarden used one Valkey connection. No per-channel worker
or connection was introduced.

## Shared bodies, sparse traffic and durability

The exact retained encoded body bytes were independent of recipient count:

| Body size | Publications | Stored bodies | Encoded body bytes at 1/8/32 recipients |
| --- | ---: | ---: | ---: |
|1 KiB|32|32|43,776|
|16 KiB|32|32|699,136|

These counts measure the body hash, excluding headers/reference metadata. Tests
also verify that unresolved-read journals contain references and can retain a body
after channel deletion, then release it after acknowledgment or expiry. No body
leaks were observed after the benchmark's final successful consumption.

Across the sparse cases, all 576 deliveries were verified. The largest observed
publication call took 8.22 ms. The largest observed delivery took 256.41 ms, including
parent-driver dispatch and sequential per-process inbox draining. These are not
preblocked-consumer, full SDK or model-response latencies. There are only 18 sparse
publications; no extreme-tail latency claim is made.

In the twelve-second idle window, median CPU time was 7.05 ms for all eight clients
together (1.24 ms for the worst client), 6.67 ms for ZenGarden and 9.86 ms for Valkey.
This includes the five-second heartbeat interval. The ordinary two-second idle
windows can omit heartbeat activity.

Direct remote throughput medians were 163–242 publications/s across the main cases.
Channel medians were 29–139 publications/s, each producing 1–32 independent deliveries.
Channel timings include Peek/pin checks, shared-storage inspection, rewrite overlap
and draining; they are not pure publication throughput. Burst p95 includes backlog,
rewrite and drain order. Sparse agent coordination, bounded RAM and durable atomic
outcomes are the priorities; no throughput target or weaker durability mode was added.

For the same direct 8×4 workload, AOF file growth before rewriting was 26.06 MiB versus
47.52 MiB in the historical Phase 3A run. Recovery journals now retain IDs rather than
body copies. File growth is not disk-write count, and this cross-run comparison is
not an I/O profile. Channel cases rewrite during the workload, so their ending AOF
size is reported separately rather than mislabeled as total append volume.
Process disk I/O counters were unavailable through psutil on this platform.

## Validation boundary

Independent test-design, executable-test and implementation reviews passed.
Validation includes full root race tests, full real-Valkey service race tests twice,
focused concurrency/fault cases five times, both module vets, build/dependency
checks, and a two-process channel demo with a service restart during a successful
save. Protocol/store version 2 requires a fresh directory; old stores are rejected
without migration or reset.

These Phase 3B samples did not establish full-application 32 MB compliance.
The subsequent [integrated resource gate](zengarden-integrated-evaluation.md)
now evaluates real adapters against local fake histories/tools on macOS and Linux
and records the remaining RAM failures separately.
