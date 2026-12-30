# Phase 5 messaging resource check

All **144 measured trials passed workload and data-integrity checks**. This is a focused default-configuration comparison. The former fixed per-process RAM target is retired; memory measurements are informational.

The candidate includes Phase 5 messaging and concurrent lifecycle/callback API changes. Results compare the complete frozen builds; individual differences cannot be attributed solely to Phase 5. Later workspace changes are outside the measured snapshot.

## Results

Each peak below is the largest individual client’s full-lifetime RSS, using the maximum of sampled, self-reported, and exit high-water values. The table shows the **median of three trials**, in MiB. ZenLoop has no fixed RAM ceiling.

| Workload | Mode | macOS baseline | macOS candidate | Linux baseline | Linux candidate |
| --- | --- | ---: | ---: | ---: | ---: |
| Idle32 | disabled | 18.91 | 18.92 | 16.39 | 16.31 |
| Idle32 | embedded | 18.70 | 19.09 | 16.44 | 16.25 |
| Idle32 | remote | 20.23 | 20.12 | 17.06 | 17.06 |
| Sparse8×4 | disabled | 17.94 | 18.08 | 16.11 | 16.20 |
| Sparse8×4 | embedded | 18.14 | 18.23 | 16.09 | 16.22 |
| Sparse8×4 | remote | 19.28 | 19.20 | 17.88 | 16.55 |
| Burst4of8 | disabled | 36.42 | 36.50 | 37.52 | 37.29 |
| Burst4of8 | embedded | 51.50 | 50.94 | 58.81 | 55.86 |
| Burst4of8 | remote | 41.52 | 39.30 | 40.30 | 46.15 |
| Fanout32 | disabled | 18.83 | 18.73 | 16.38 | 16.51 |
| Fanout32 | embedded | 71.25 | 75.77 | 65.87 | 71.88 |
| Fanout32 | remote | 78.64 | 78.36 | 76.88 | 82.52 |

Disabled sparse and fanout are no-message controls. Each process in sparse contains four sessions; eight processes participate. Idle and fanout use 32 separate SDK sessions in one process.

| Platform/build | Valid trials | RAM failures | Largest client peak (bytes) |
| --- | ---: | ---: | ---: |
| macOS baseline | 36 | 15 | 83,181,568 |
| macOS candidate | 36 | 15 | 83,722,240 |
| Linux baseline | 36 | 15 | 82,776,064 |
| Linux candidate | 36 | 15 | 88,666,112 |

macOS embedded fanout median peak increased **71.25→75.77 MiB (+6.3%)**. Its median provider request count changed 125→149, active allocation bytes 65,298,064→76,584,632, and client CPU 99.5→112.4 ms. Different batching is observed; these trials do not establish a universal improvement or zero overhead.

The first macOS candidate remote burst and sparse trials also had localized latency tails: maximum publication **4117.7 ms** and **2244.2 ms**, respectively (baseline maxima 24.1/8.6 ms). The other two sparse repetitions had publication maxima 6.78–7.79 ms; the other burst repetitions had 28.85–30.50 ms. All observations remain included. No host-sleep or integrity failure was detected; the cause of the localized tails is unresolved. No selective retries or protocol changes were used to erase them.

Linux also shows higher median peaks: remote burst **40.30→46.15 MiB (+14.5%)**, embedded fanout **65.87→71.88 MiB (+9.1%)**, and remote fanout **76.88→82.52 MiB (+7.3%)**. Remote burst retained 408 requests while median active allocations fell 1,384,233,896→1,361,473,440 B and wall time fell 2.38→1.69 s. Different pacing and GC timing are a plausible explanation for higher peaks with fewer allocations, **an inference rather than an established cause**. The native multi-second sparse-publication tail did not recur in Linux: maximum 5.69 ms versus baseline 6.20 ms.

## Idle work and queue operations

Every measured idle window retained unchanged Peek/Consume counters. CPU below is the median worst individual client over the dedicated 12-second idle32 trials; goroutines are observed after that window. Linux CPU counters have coarse tick resolution, so a zero observation does not establish zero overhead.

| Platform/mode | Baseline idle CPU (ms) | Candidate idle CPU (ms) | Baseline goroutines | Candidate goroutines |
| --- | ---: | ---: | ---: | ---: |
| macOS/disabled | 0.113 | 0.060 | 37 | 37 |
| macOS/embedded | 0.166 | 0.038 | 69 | 69 |
| macOS/remote | 0.895 | 0.912 | 75 | 75 |
| Linux/disabled | 0.000 | 0.000 | 37 | 37 |
| Linux/embedded | 0.000 | 0.000 | 69 | 69 |
| Linux/remote | 10.000 | 0.000 | 75 | 75 |

The following are median **active-phase SDK method calls summed over the workload’s clients**, not wire-request counts or equivalent-cost operations. Default idle scheduling now reserves and consumes directly instead of peeking first. Consume itself can involve several durable RPC operations.

| Platform/workload (remote) | Baseline Peek | Candidate Peek | Baseline Consume | Candidate Consume |
| --- | ---: | ---: | ---: | ---: |
| macOS/sparse | 71 | 0 | 12 | 36 |
| macOS/burst | 2447 | 0 | 608 | 1124 |
| macOS/fanout | 191 | 0 | 1088 | 1088 |
| Linux/sparse | 70 | 0 | 12 | 36 |
| Linux/burst | 2903 | 0 | 608 | 1124 |
| Linux/fanout | 213 | 0 | 1070 | 1088 |

Allocation, active CPU/time, connections, shared-service resources, publication latency, provider request counts, and per-case min/median/max values are retained in the [compact JSON report](messaging-phase5-resources-summary.json). Batching and provider completion-request counts can vary with timing; changed pacing can affect peaks. Cumulative allocation bytes are not a decomposition of resident RAM.

## Method and provenance

- Representative OpenAI adapter with deterministic loopback HTTP responses and tools; no inference, API keys, or real-provider network access. New delivery/lifecycle hooks use defaults; the existing probe OnEvent observer remains enabled and counts model completions.
- The existing Phase 4 workloads retain 50 exchanges, 4 KiB tool results, native replay checks, 1 KiB/16 KiB publications, complete histories, and three repetitions. Sparse sends six messages five seconds apart over 30 seconds. There are 36 trials per platform/build.
- Each platform/build verifies 1,800 tool calls, 1,956 publications and 13,860 matched recipient observations. Remote burst trials retain AOF rewrites and fsync-before-success durability.
- Runtime environment has unset GOGC, GOMEMLIMIT and GOMAXPROCS. No history truncation, concurrency cap changes, pooling, GC tuning, or request-streaming changes were used to lower measurements.
- Native macOS and Linux containers are separate observations. Go1.27.3, psutil7.2.2, and Valkey9.1.3 are recorded with platform metadata. Linux uses the pinned Phase 4 measurement image and GNU time to isolate actual Go-child RSS from Python pre-exec resource usage. Fixture and launcher resources are separate from SDK/runtime deployment totals.
- Three repetitions are observations, not latency SLOs. Sampling can miss brief peaks; lifetime high-water counters are also used. Other host applications are uncontrolled, and RSS sums double-count shared pages.
- Baseline binaries were built from the workspace with matching source hashes before and after compilation. Candidate binaries and Linux test executables were built from an isolated source snapshot with unchanged hashes. Build source roots differ. Source manifests and binary hashes are retained locally. Subsequent workspace edits include callback formatting/named-return cleanup and Garden callback-error priority guards; they are not part of these measurements.
- Two unmeasured freeze attempts were preserved: the first failed source-stability verification on concurrent error-text editing; the second caught new publication callback tests before their concurrent stage-label implementation. Neither contributed any resource trial.

Raw evidence, frozen sources/binaries, provenance, exact commands and the case-selection wrapper are under `bin/phase5-evaluation/` (ignored local artifacts). The wrapper imports the frozen Phase 4 controller and selects only idle32, sparse, burst and fanout. See [Garden measurement instructions](broker-measurements.md#integrated-sdk-resource-measurements) for the underlying runner.

The sealed candidate passed Linux probe tests for all four provider adapters, SDK delivery/scheduling cases, remote-client cases and the full real-Valkey Garden suite. The public feature contract is documented in [messaging](../../public/adk/03-reference/03-runtime/10-message-delivery.md).

The [Phase 4 evaluation](../../.archive/zengarden-integrated-evaluation.md) still records the complete 792-trial gate and its 250 RAM failures. Those historical pass/fail labels refer to the retired target; this reduced matrix covers different workloads.
