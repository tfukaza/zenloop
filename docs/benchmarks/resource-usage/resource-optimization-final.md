# Immutable SDK and remaining resource optimizations

The remaining performance pass makes a clean SDK API cutover, replaces `grep`
with `search`, batches transcript writes, and reduces provider serialization and
small-response buffering. All model workloads are deterministic and local.

**SDK and compaction.** Requests, messages, tool definitions, raw JSON, and scoped
provider replay are immutable values. Histories, context windows, callbacks, and
cursors share payloads; explicit `Input()` construction values support edits.
There are no compatibility aliases. See the [API guide](../../public/adk/03-reference/03-runtime/03-conversation-history.md).
Native signatures, unknown fields, number lexemes, counting, and provider switches
are covered by adapter tests. Sandbox catalog decoding has explicit exact-number
round-trip and actual Python-runner regression coverage.

Compaction compares immutable prefixes and measures payload lengths without
copying full histories or building result envelopes. The existing 1,000-exchange
hybrid-count benchmark fell from roughly **1.49 ms / 11.6 MB allocated** to
**3.784 µs / 2 bytes allocated**. These are operation costs, not process RSS.
A real no-op compaction benchmark with 48 messages allocated about 2,956 bytes
at each of 1, 4, and 16 MiB of payload, rather than scaling with payload bytes.
The permanent suite now includes `growth-fake-compaction`: exact context-check,
model-call, tool-call, history, and zero-HTTP assertions at all three sizes.

**Search and file reads.** `search` has `content` (default), matching `files`, and
matching-line `count` modes. It validates complete files before publishing staged
results, bounds memory/output, and preserves earlier results on operational
errors. Approved host access, symlink traversal, and ancestor-cycle handling are
integrated with the concurrent filesystem redesign. The old `grep` selection and
Go type are removed.

Streaming Go won the comparison against a compliant ripgrep wrapper. For the
64-file content fixture, representative medians were about 1.0 ms Go versus
168 ms for ripgrep, including complete-file validation, process startup, and
output parsing. This is a comparison of equivalent tool work, not a claim that
Go's regex engine universally outperforms native ripgrep. No ripgrep runtime
dependency or backend selector ships. See the [search measurements](../../../bin/search-optimization/README.md).

Numbered reads reuse line buffers, avoid formatting skipped-line prefixes, and
avoid per-line context boxing and loop-counter escapes. In the skip-to-line-4000
benchmark, allocated bytes fell **390,058 → 5,704** and allocations
**11,931 → 25**. The 2,000-line page fell **570,958 → 285,389 allocated bytes**.

The [permanent SDK Search probe](../../../experiments/search/README.md) checks actual
tool results with a fake model, one/four concurrent agents, and fresh processes.
Its controller retains raw protocol replies, bounded deadlines, PID identities,
sampled RSS, worker lifetime HWM, CPU, logical bytes, and nullable OS I/O counters.
These small single-tool-round workloads do not represent the complete CLI or an
arbitrarily large conversation.

**Serialization and HTTP.** Immutable native JSON writes directly through a
focused map/list encoder. Requests without such values use the standard encoder;
the first universal implementation regressed ordinary requests and was rejected.
Cycles and deeply nested ordinary values retain standard-library handling.
An additional Anthropic projection change exposes its native blocks to this same
path. Representative native OpenAI and Anthropic history microbenchmarks reduce
allocated bytes by approximately 31–34%; large plain-text requests retain the
standard path. Full-process results remain the acceptance evidence.

A bounded response reader uses bounded allocation hints only for
positive content lengths up to 64 KiB; actual bytes still enforce the limit.
Unknown, huge, and absent lengths retain the standard read path. The known-16-KiB
microbenchmark fell about 51% in allocated bytes. Incorrect lengths, trailing
data, read errors, closure, and boundary sizes have regression tests. Neither
response streaming nor a general JSON parser was added.

**Transcript semantics.** Enabled logs use a bounded 16 KiB buffer. Flushes occur
before terminal callbacks/Wait, explicit edit completion, delivery acknowledgment,
and close, or earlier when full. Write errors can surface after in-memory edits
were accepted; those edits are not rolled back. Failed tasks retain usage and
call counts but publish neither answer field. Sticky failures reject later work.
No background writer or weaker queue acknowledgment durability was introduced.

**Final process results.** All 48 interleaved trials and nine additional trials
passed. Values below are medians of three fresh-process trials per build, using
the immediately preceding optimized build as the baseline:

| Workload | Peak RSS before → after, MiB | Client CPU before → after, seconds | Allocations before → after, MiB |
|---|---:|---:|---:|
| OpenAI, four agents, remote | 29.45 → 26.80 | 0.47 → 0.44 | 425.10 → 326.58 |
| Anthropic, four agents, remote | 28.47 → 26.86 | 0.46 → 0.47 | 421.01 → 385.90 |
| OpenAI, 16 MiB tool history | 192.25 → 161.62 | 7.25 → 6.09 | 32,266.12 → 21,220.77 |
| Fake model, 16 MiB tool history | 56.36 → 53.22 | 0.09 → 0.10 | 251.18 → 260.64 |
| Transcript workload | 24.59 → 22.89 | 0.08 → 0.07 | 104.57 → 80.71 |

All twelve final-candidate four-agent native-provider trials stayed below 32 MB, including
Google and Inception. Their largest client peak was 27.27 MiB. Large histories
still exceed the target. The new no-op compaction growth workload peaked at a
median 53.98 MiB with 16 MiB of useful tool content, exactly 512 context checks
and 512 primary calls, and no HTTP or auxiliary summary calls.

The fake growth workload allocated about 3.8% more despite lower peak RSS and
the compaction improvements. Fake-core CPU increased by about 7 ms and fake-growth
CPU by about 8 ms. Anthropic CPU was essentially flat. These results do not establish
a universal CPU improvement. Queue-only median RSS was 19.16 → 18.84 MiB in the
final run; the earlier intermediate run went in the opposite direction. All
observations remain available.

The final-source standalone Search probe also passed all 18 trials. Its maximum
four-agent RSS was 12.44 MiB; see the [final raw results](../../../bin/search-optimization/sdk-resources-final/summary.json).
It links SDK/builtin functionality without the full CLI/provider set and makes
one tool call per agent, so it must not be substituted for native-history results.

**Evidence and limits.** The [final interleaved comparison](../../../bin/immutable-cutover/integrated-final/report.md)
reruns unmodified previous-candidate binaries and final candidate binaries on
eight identical workloads, three repetitions each. The
[additional current-provider and compaction trials](../../../bin/immutable-cutover/additional-final/report.md)
cover the renamed Google/Inception providers and the new no-op workload.
Original manifests and binary hashes remain intact; both builds use the current
measurement harness for shared workloads. Provider renaming and host-access
changes from concurrent work are included, so whole-build differences cannot be
attributed exclusively to one helper.

Allocation figures use ready-to-retained checkpoints; client CPU uses
ready-to-released. Peak RSS is the maximum of sampled RSS and lifetime HWM.
The target is 32,000,000 bytes (30.52 MiB), report-only. OS I/O is unavailable on
macOS and remains null; logical file bytes and AOF size are not physical disk
traffic. Separate profiling and race runs do not enter primary aggregates.

The earlier [48-trial intermediate comparison](../../../bin/immutable-cutover/integrated/report.md)
is retained, including the Anthropic allocation regression that motivated the final
encoder projection change. Rejected HTTP buffer/decoder and encoding experiments
remain under `bin/httpbody-optimization`, `bin/empty-consume-optimization`, and
`bin/provider-direct-json`. Source, raw trials, outliers, failures, and validation
logs are retained rather than overwritten.

Root and real-Valkey Garden race suites and vet passed, as did build-combination
and provider/sandbox isolation checks. Provider race/vet checks passed again after
the final Anthropic projection change. Python evaluation checks passed 35 tests,
with two Linux-only cases skipped on macOS; all five Search controller tests passed.
Separate reviews covered test designs, implementations, and the final raw
measurement calculations. Earlier gate failures and their corrected regressions
remain in the validation logs.

After measurement, the standalone `experiments/messaging` module was tidied to
match the root dependency graph (`x/sys` v0.47.0 → v0.49.0), and its tests passed.
Only that module’s `go.mod`/`go.sum` differ from the archived measured Go sources;
none of the measured binaries link that nested module. The original source
archive and manifests remain unchanged. The source-hash follow-up is recorded in
[provenance](../../../bin/immutable-cutover/final-source-followup.json).
