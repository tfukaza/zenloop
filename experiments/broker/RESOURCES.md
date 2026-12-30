# Permanent resource workloads

See the [first baseline and allocation findings](../../docs/benchmarks/resource-usage/resource-baseline.md)
for measured results and the limits of interpreting them.

Run from the repository root with Go 1.26+, Python 3.12+, and `psutil` installed.
Every model is deterministic and local; these commands make no vendor API calls.

```sh
python -m pip install psutil==7.2.2
python experiments/broker/resources.py --suite quick --output bin/resources-quick
python experiments/broker/resources.py --suite full \
  --valkey /absolute/path/to/valkey-server --output bin/resources-baseline
python experiments/broker/resources.py --suite full \
  --valkey /absolute/path/to/valkey-server --compare bin/resources-baseline \
  --output bin/resources-comparison
python experiments/broker/resources.py --case history-four-remote --diagnostics \
  --valkey /absolute/path/to/valkey-server --output bin/resources-diagnostic
```

Output directories must be new. The full suite runs three repetitions, each in
fresh processes with fresh Broker storage; `--repeats` selects a different count.
The quick suite runs one repetition without Valkey. `--case` can repeat to select
individual named workloads. Diagnostics add separate instrumented trials; they
never contribute to the primary performance aggregates.

The comparison command reruns the baseline's frozen binaries interleaved with
new binaries. It rejects incompatible workload, platform, toolchain, and runtime
settings. A prior static report is not used as a timing comparison. Keep the
entire output directory, including binaries and manifests, to make comparisons.

## What is exercised

| Workload | Purpose |
|---|---|
| Empty worker and 1/8/32 idle sessions | Separate process/runtime, session, and messaging overhead; 12-second idle windows |
| Fake core, 1/4 active agents | Isolate the harness from provider serialization and HTTP |
| All four native adapters, 1/4 active agents, all messaging modes | 50 tool exchanges per active agent, 4 KiB results, 1 KiB opaque replay per exchange |
| Fake growth with the real no-op compaction policy | Fixed 512 model calls and 512 context checks at 1/4/16 MiB, no summary or HTTP calls |
| Fake/OpenAI history growth | One unchanged history at 1, 4, and 16 MiB of raw tool content, in 64 KiB increments |
| Bursts, 32-agent fanout, six isolated targeted messages | Active and idle delivery, exact recipient/body/identity checks |
| Queue-only and bare Valkey controls | Separate client/harness costs from durable storage costs |
| Transcript and deterministic file tool | Separate logging writes and logical file reads |

Messaging is disabled, embedded, or remote as named by each case. Remote cases
use Broker's private Unix socket and an owned Valkey process with AOF and
`appendfsync always`. The harness, Broker, Valkey, fixture, and diagnostic proxy
are distinct processes. The fixture's retained request validation state is not
charged to the ZenLoop client. These measurements do not include real inference,
internet latency, TLS, containers, or third-party coding agents.

The full matrix has 57 cases. `growth-fake-compaction` uses a deterministic
reported byte-based token count and a deliberately high compaction budget, so it
exercises prefix comparison and immutable window inspection without summaries.
Its `context_checks` ledger must equal the exact primary model-call count. The
historical first baseline had 56 cases; the added case has no historical result.

History workloads have fixed model-call counts. Concurrent burst and fanout
delivery can batch messages differently between runs, changing continuation
counts and history sizes. Their publication/recipient payloads are fixed; compare
their recorded model-call counts alongside CPU and memory results.

## Reading the results

Each trial retains its raw `result.json`, process stderr, and phase checkpoints.
The manifest records the workload, binaries, build metadata, and environment.
`summary.json` and `report.md` aggregate primary trials. Failed and skipped trials
remain visible; integrity errors fail the command. Resource levels are report-only.
The 32,000,000-byte per-client RSS target is an annotation, not a runtime cap.

- **Logical bytes** count useful prompts, tool output, native replay, and messages.
  They are not a heap estimate. Broadcast bodies have both unique publication
  bytes and logical per-recipient bytes.
- **Live Go heap and runtime reservations** are separate from process RSS.
  `TotalAlloc` is cumulative allocation traffic, not retained memory. Go may hold
  reusable pages after objects become unreachable.
- **RSS** includes memory outside live Go objects. Sampled peaks and process
  high-water marks are recorded separately. Never add separate process peaks and
  call the sum a simultaneous peak. MiB is 1,048,576 bytes; the target uses decimal MB.
- **CPU seconds** measure work; wall seconds include waits. CPU percentage uses
  one core as 100%, so parallel work can exceed 100%. Runtime checkpoints and
  controller synchronization add measurement overhead, especially for tiny cases.
- **HTTP bytes** are request/response body bytes, excluding headers and framing.
  Worker and fixture counts must agree; fixture registration and verification
  are separate control traffic. Broker's diagnostic proxy additionally counts
  client-facing socket bytes, connections, operations, and successful event-stream
  newline frames. Frames include readiness and coalesced notifications, not just
  message delivery. Request counts are not inferred from connection counts.
- **Valkey counters** include observer INFO traffic and internal Lua commands.
  Command counts are not equivalent to network round trips. Disk/AOF sizes and
  OS I/O counters describe different things; unsupported OS counters stay `null`.

Primary checkpoints do not clone `History()` or force garbage collection.
Native fixtures independently validate outgoing history and replay. Correctness
tests inspect owned snapshots separately. The tool and serialized-request gates
hold work at defined points for sampling; their wall time includes controller
round trips. Growth checkpoints continue the same histories without compaction.

## Diagnostics and ongoing checks

Diagnostic runs write CPU, heap/allocation, blocking, and execution trace files,
plus metadata-only JSONL events. Events omit prompts, tool bodies, credentials,
and opaque replay. Explicit retained-GC and released-GC checkpoints help separate
reachable state from reclaimable objects. Profiling, trace capture, GC, and proxy
costs make these runs unsuitable for primary CPU/RSS comparisons.

```sh
go tool pprof -top /path/to/cpu.pprof
go tool pprof -top -alloc_space /path/to/retained-allocs.pprof
go tool trace /path/to/trace.out
go test -race ./experiments/broker/internal/resourceprobe ./experiments/broker/traffic
python -m unittest discover -s experiments/broker -p 'test_resources*.py'
```

Pull requests run deterministic Go/Python checks and the quick suite. The existing
Valkey CI job runs a remote fixture case. The manual `Resource baseline` workflow
runs the full Linux matrix with pinned Valkey and uploads raw artifacts even when
a check fails. Compare numbers only within matching environments; keep macOS and
Linux results separate. Avoid concurrent builds or other benchmarks while measuring.

Queue design and these messaging scenarios credit
[Kaleado/nqueue](https://github.com/Kaleado/nqueue) and
[Kaleado/nchat](https://github.com/Kaleado/nchat) as inspiration.
