# Resource optimization results — November 1, 2026

This pass implements the measured improvements identified in the
[resource analysis](resource-optimization-analysis.md). Parallel implementation
and independent reviews covered history ownership, provider encoding, remote
consumption, and file-search behavior. No provider API calls were paid for.

**Changes.** Internal model requests now copy message order while sharing immutable
admitted payloads. Public history, context-window, and prepared-request inspection
still return independent mutable copies. Previous prepared requests retain their
exact prompt, ordering, native replay, and token-count semantics after edits.

Tool envelopes use a pre-sized string builder and the standard JSON encoder,
avoiding the final payload-sized byte-to-string copy. The envelope representation
and invalid-data fallback remain unchanged. This common path serves all four
providers without introducing caches, pools, dependencies, or provider state.

Garden completes authoritative empty, non-waiting consumes without reserving an
inbox; clients omit the corresponding abort request. Durable sequence/result
journals remain in place. Waiting consumers, uncertain outcomes, failed handlers,
reconnects, and actual message saves retain their reservation/recovery behavior.
Wire and store versions remain 1.

The builtin `grep` matches directly against the already validated file bytes and
copies only matching lines into output strings. Whole-file UTF-8/binary checks,
line numbering, CRLF handling, output limits, cancellation, and workspace access
rules remain intact. This removes a whole-file copy; it does not remove file reads
or the existing explicit-file probe/open sequence.

**Combined process measurements.** All 60 interleaved trials passed: ten selected
workloads, three fresh-process repetitions per build. The comparison reran the
prior baseline's unmodified frozen binaries alongside the candidate on the same
host and toolchain; it did not compare today's timings against old report values.
The baseline manifest was projected onto those exact ten workloads, with original
binary hashes and provenance retained in the artifacts.

Median peak RSS and client CPU seconds, excluding startup and final exit:

| Workload | RSS before → after, MiB | CPU before → after, seconds |
|---|---:|---:|
| Fake model, four agents | 29.70 → 23.98 | 0.05 → 0.04 |
| OpenAI, four agents, remote | 30.91 → 28.98 | 0.66 → 0.48 |
| Anthropic, four agents, remote | 31.28 → 28.75 | 0.66 → 0.49 |
| Google, four agents, remote | 31.81 → 28.70 | 0.66 → 0.51 |
| Inception, four agents, remote | 31.20 → 28.59 | 0.61 → 0.47 |
| Fake model, 16 MiB tool history | 124.89 → 55.88 | 0.46 → 0.09 |
| OpenAI, 16 MiB tool history | 280.86 → 196.81 | 7.65 → 7.33 |
| Remote queue only, 16 KiB messages | 18.70 → 18.72 | 0.06 → 0.05 |

All twelve candidate four-agent native-provider trials stayed below the decimal
32 MB target (30.52 MiB); their largest peak was 29.86 MiB. The same baseline
cases exceeded it in all twelve trials. Both large-history cases still exceeded
the target in every repetition: total exceedances fell from 18/30 baseline trials
to 6/30 candidate trials. This is evidence for these workloads, not a universal
process memory bound. Queue-only RSS was effectively unchanged.

Fake-growth cumulative allocation traffic fell from 4,882.62 to 250.86 MiB,
approximately 95%. OpenAI growth fell from 41,388.20 to 32,186.35 MiB,
approximately 22%. Its CPU improvement is modest despite the RAM reduction:
encoding and replaying the growing context remain expensive. The 512 generation
requests still transmit approximately 4.10 GiB. Four-agent provider workloads
retain their fixed 400 calls; no history or native replay was dropped to obtain
the reductions. Unforced retained-heap checkpoints vary with GC timing and are
not used as an exact ownership breakdown.

**Focused measurements.** These are operation-level measurements, not RSS savings:

| Workload | Before | After |
|---|---:|---:|
| Internal snapshot, 1,000 exchanges: allocated bytes | 1,592,457 | 360,448 |
| Internal snapshot: allocations | 4,001 | 1 |
| Internal snapshot: median elapsed | 250 µs | 43.5 µs |
| Plain 4 KiB tool envelope: allocated bytes | 9,862 | 5,027 |
| OpenAI 50-result request: allocated bytes | 1,746,772 | 1,503,803 |
| Grep no-match file: median allocated bytes | 974,664 | 676,329 |
| Grep sparse-match file: median allocated bytes | 627,624 | 443,364 |
| 128 empty remote checks: median elapsed | 0.965 s | 0.480 s |
| 128 empty remote checks: AOF growth | 147,712 bytes | 41,728 bytes |

The snapshot comparison measures public deep copying versus the new private
read-only path on the same history. Public snapshot costs intentionally remain.
Envelope/request microbenchmarks support allocation reductions; noisy CPU timings
are not used to claim a general provider speedup. Grep cases use repeated source
lines with warm filesystem caches, not cold-storage throughput.

The queue measurement used fresh stores in baseline/candidate/candidate/baseline
order, with 128 explicit empty checks and `appendfsync always`. Both candidate
trials also used less CPU in the client, Garden, and Valkey. Removing one of two
HTTP operations per empty consume explains the request reduction; the remaining
begin operation still writes its durable replay result. AOF growth is not a
measurement of physical bytes written by the storage device.

**Rejected or deferred work.** A bounded JSON decoder experiment increased the
complete local remote-post benchmark's allocation traffic from about 2.04 MB to
2.64 MB for 32 × 16 KiB messages and increased elapsed time. It was reverted;
boundary/error regression tests and the benchmark remain. Compaction still uses
owned public request snapshots; a separate optimization would need a measured
design that avoids introducing unnecessary public API machinery. Transcript
buffering and weaker queue durability were not introduced.

Raw evidence:

- [Integrated baseline/candidate comparison](../../../bin/resource-optimizations/integrated/report.md)
- [History snapshot samples](../../../bin/history-snapshots-optimization.txt)
- [Envelope/provider samples](../../../bin/encoding-optimization)
- [Grep before](../../../bin/resource-optimizations/grep-before.txt) and [after](../../../bin/resource-optimizations/grep-after.txt)
- [Queue and rejected decoder experiment](../../../bin/empty-consume-optimization/README.md)

**Validation.** Root and real-Valkey Garden race suites and vet passed. Provider
and sandbox build combinations passed. Python evaluation tests passed 34 cases,
with two Linux-only cases skipped on macOS. Independent test-design and code
reviews passed. Regression coverage includes frozen requests across structural
edits, concurrent token counts and snapshot mutation, exact envelope bytes,
non-waiting empty-result replay after later publication, lost replies, waiting
consumer exclusion, file line boundaries, and bounded remote-response errors.
