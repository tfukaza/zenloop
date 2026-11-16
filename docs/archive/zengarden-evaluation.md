# ZenGarden Phase 3A resource evaluation

The lightweight client adds about **1.3–1.6 MiB at readiness** over the same
adapter-linked disabled executable in these trials. Its largest observed
post-readiness peak was **22,413,312 bytes (21.38 MiB)** across all 48 trials.
This is below the 32,000,000-byte per-client target for this workload. It does
**not** establish the later full provider/tool resource gate or startup peaks.

ZenGarden/Valkey remain shared costs. Embedded is still the smaller, faster option
for in-process-only messaging; the service adds IPC and the explicitly requested
durable restart recovery. Messaging stays optional and off by default.

## Workload and reproducibility

Measured on macOS 26.6.2 / Apple M4 arm64, Go 1.27.3 and native Valkey 9.1.3 with
the platform allocator. No LLM calls, credentials, process-wide GC tuning or race
instrumentation. Test/build work stopped during resource collection.

The 45 main trials cover five topologies × disabled/embedded/remote × three
repetitions. Each constructs identical idle SDK sessions. Enabled modes exercise
128 direct messages per client with 1 KiB then 16 KiB bodies, validating identities,
full contents and per-inbox sequence. Remote processes exchange messages in a
ring. Embedded processes use independent local queues; they do not provide IPC.

All modes link the remote client, so disabled is **adapter-linked disabled**, not
an SDK-only executable. SDK sessions are not bound to messaging in this probe;
raw inbox traffic beside those sessions isolates broker/transport overhead. Real
SDK scheduling is verified separately by deterministic fake-model integration tests.

CPU/RSS collection starts after every process reports ready, excluding construction
peaks. RSS is sampled every 20 ms; brief peaks can be missed. No polling timers
run in queue consumers. Each remote trial also observes a successful completed
AOF rewrite. Three supplemental 8×4 remote trials use 12-second idle windows to
include the default five-second heartbeats; main idle windows are two seconds and
may omit heartbeat cost.

Run the [reproducer](../../garden/README.md#check-and-measure), then:

```sh
python3 zengarden/summarize.py bin/zengarden-evaluation/my-run \
  --output docs/zengarden-evaluation-summary.json
```

The committed [machine-readable summary](zengarden-evaluation-summary.json)
contains distributions and binary hashes. Original results, metadata, supplemental
heartbeat trials and frozen executables are in ignored local directory
`bin/zengarden-evaluation/native-01/`. Smoke runs are excluded.

## Client RAM

MiB (1,048,576 bytes), median of three trial values. For multi-process cases each
trial uses its **largest individual client**, never summed RSS divided by clients.
Peak includes traffic and the rewrite-observation window, after readiness only.

| Processes × agents | Disabled ready | Embedded ready | Remote ready | Embedded peak | Remote peak |
| --- | ---: | ---: | ---: | ---: | ---: |
| 1 × 1 | 14.23 | 14.22 | 15.58 | 18.20 | 20.19 |
| 1 × 8 | 14.42 | 14.36 | 15.69 | 18.39 | 20.39 |
| 1 × 32 | 14.50 | 14.55 | 16.08 | 18.27 | 20.27 |
| 2 × 4 | 14.45 | 14.39 | 15.69 | 18.47 | 20.34 |
| 8 × 4 | 14.44 | 14.48 | 15.73 | 18.80 | 20.86 |

The worst-client peak range for 8×4 remote was 20.56–21.38 MiB across repetitions.
The supplemental long-idle trials did not exceed that maximum. Readiness overhead
stays approximately fixed as agent count grows; connections are process-shared.

## Shared cost and connections

MiB, medians of three main trials. Component peaks are independent and must not
be added to reconstruct the simultaneous deployment peak.

| Remote topology | ZenGarden ready | Valkey ready | ZenGarden peak | Valkey peak | Simultaneous deployment peak |
| --- | ---: | ---: | ---: | ---: | ---: |
| 1 × 1 | 13.42 | 5.30 | 21.33 | 14.02 | 55.88 |
| 1 × 8 | 13.86 | 5.38 | 21.22 | 13.83 | 55.47 |
| 1 × 32 | 13.86 | 5.45 | 19.88 | 11.11 | 51.50 |
| 2 × 4 | 14.00 | 5.41 | 22.88 | 17.97 | 81.08 |
| 8 × 4 | 14.83 | 5.53 | 26.50 | 40.50 | 231.14 |

Deployment RSS sums clients, service and Valkey at each sample and therefore can
double-count shared physical pages. AOF rewrite children were not captured by
20 ms sampling in any trial; their zero sampled value means **unobserved**, not
zero memory. The reported peaks include the rewrite window but cannot bound an
unsampled child peak. Rewrites happened after draining the test backlog; they do
not establish rewrite behavior under a full persistent backlog.

OS snapshots showed two Unix connections per remote client at readiness and two
or three at the end, independent of agent count. ZenGarden used one Valkey
connection, regardless of client count. Clients hold one notification stream plus
at most two control connections. The 1/8/32-agent remote samples observed 8/15/39
client goroutines after workload completion, versus 2/9/33 with embedded queues.
These are snapshots, not goroutine peaks.

## CPU, disk and throughput

For the supplemental 8×4 topology, median CPU time over **12 idle seconds** was:

| Component | CPU milliseconds |
| --- | ---: |
| All eight clients together | 4.65 |
| Worst individual client | 0.72 |
| ZenGarden | 5.24 |
| Valkey | 10.05 |

This includes heartbeat and lease-maintenance activity. Low CPU time does not
mean zero timers, zero I/O, or low publication latency.

The service uses AOF `appendfsync always`, including during rewrite. Accepted
mutation results and reservations are durable before success. Main remote burst
throughput medians were approximately 152–233 messages/second depending on topology/body
size; the 8×4 medians were 229/s for 1 KiB and 209/s for 16 KiB. Embedded medians
ranged from about 35,000 to 853,000/s across the different short workloads. These
are different capabilities and durability contracts, not a serialization benchmark.

Publication happens for the full burst before consumption. Consequently p95
includes backlog accumulation and sequential drain order: roughly 0.50–0.67 s
for single-process remote cases and 4.24–4.46 s for 8×4. These are **backlog-burst
latencies**, not steady-state transport or interactive response latency.

Before rewriting, AOF growth was about 5.94–6.00 MiB per single-client trial and
47.52 MiB for 8×4. These are file-size changes, not disk-write counts: rewrites and
fsync add I/O that file growth cannot quantify. Process disk I/O counters were
unavailable through psutil on this platform and remain null in raw results.
All 18 observed rewrites (main plus supplemental) completed successfully.

The durability choice has a substantial throughput/latency cost in this setup.
No persistence relaxation, write batching, or alternative retry semantics were
introduced to improve the numbers. A future performance change needs its own
measurements and must preserve the reviewed guarantees.

## Validation and remaining gate

Independent test-design and implementation reviews completed. Validation covers
root race tests, service real-Valkey race tests twice, repeated focused recovery
cases, vet, the build matrix, dependency isolation, and the two-process demo with
a service restart during a save. No provider inference was used.

The next review remains Phase 3B channel parity. The later resource gate still
needs integrated provider/tool histories, startup peaks, sustained traffic,
backlog/rewrite overlap, and Linux/container measurements. Do not adopt this
local prototype as a secured cross-container service based on this report.
