# Broker measurements

## Check and measure

Ordinary checks require neither Valkey nor provider keys:

```sh
go -C code/broker test -race ./...
go -C code/broker vet ./...
go build ./code/broker/cli ./code/broker/examples/... ./experiments/broker/...
```

Isolated real-server tests include dropped replies and actual process termination:

```sh
ZENLOOP_TEST_VALKEY_BINARY=/absolute/path/to/valkey-server \
  python3 code/broker/scripts/test-integration.py
```

See the [Phase 3B resource report](../../.archive/zengarden-channels-evaluation.md).

The resource runner needs Python/psutil (available in the existing bench virtualenv):

```sh
experiments/bench/.venv/bin/python experiments/broker/measure.py \
  --valkey /absolute/path/to/valkey-server \
  --output bin/broker-evaluation/my-phase3b-run --repeats 3 --idle-seconds 2
python3 experiments/broker/summarize.py bin/broker-evaluation/my-phase3b-run \
  --output /tmp/broker-summary.json
```

Output must be a new directory. `--smoke --repeats 1 --idle-seconds .2` validates the
runner only. Full runs include the original direct comparisons, channel fanout,
AOF rewrites during a pending backlog/read-result pins, thirty-second sparse traffic,
and twelve-second heartbeat windows. Startup and active RSS are sampled separately
at 20 ms; short peaks may be missed. Shared service/Valkey and available OS counters
are reported separately. A missed rewrite child is not zero memory, and summed RSS
can double-count physical pages. File growth is not disk-write count.

All probe modes link the remote client and create idle SDK sessions beside raw
inboxes; no inference runs. Burst latency includes backlog/rewrite/drain time.
Sparse latency includes driver dispatch and sequential per-process inbox draining.
These are not full SDK/provider/tool resource or latency guarantees.

## Queue CPU and memory attribution

The [queue review](queue-performance-review.md) compares embedded queues,
the remote client and shared service, and bare Valkey with the same AOF durability.
See the [queue-only probe](../../../experiments/broker/queue/README.md) for reproducible commands.

## Integrated SDK resource measurements

The [Phase 4 resource report](../../.archive/zengarden-integrated-evaluation.md) records
792 valid trials and the remaining RAM-budget failures. Phase 4 uses real SDK sessions and all four adapters against a separate scripted
HTTP fixture. It performs no inference, reads no API keys, and retains complete
histories. See the [historical workload specification](../../.archive/agent-messaging-plan/04-integrated-resource-gate.md).

Run this small integrated demo first (eight sessions, four active, two exchanges,
both urgent/normal message sizes):

```sh
experiments/bench/.venv/bin/python experiments/broker/integrated_measure.py \
  --valkey /absolute/path/to/valkey-server \
  --output bin/broker-evaluation/my-phase4-demo \
  --providers openai --modes embedded --scenarios burst --rounds 2 --repeats 1
```

The full native matrix uses the default fifty exchanges, twelve-second idle windows,
three repetitions and all scenarios/providers/backends:

```sh
experiments/bench/.venv/bin/python experiments/broker/integrated_measure.py \
  --valkey /absolute/path/to/valkey-server \
  --output bin/broker-evaluation/my-phase4-native
python3 experiments/broker/integrated_summarize.py \
  bin/broker-evaluation/my-phase4-native --output /tmp/phase4-summary.json
```

There are 396 trials per platform. Idle and sparse windows alone require about
forty minutes. Each trial writes its own `trial-*/result.json` and stderr logs;
the runner writes a final summary. Failed trials retain evidence and invalidate
the measurements. New output directories are required. The command's exit status
checks execution and data integrity. Summaries report memory usage without a
RAM threshold or pass/fail gate. Short, filtered, and profiled runs describe only
their selected workloads; keep runtime settings comparable when comparing builds.

On macOS, prefix long measurement commands with `caffeinate -is` to prevent idle
sleep only for that command's lifetime. It does not keep the display awake.
Host suspension or a wall/monotonic clock discontinuity invalidates a trial;
the runner preserves its failure instead of treating lease expiry as success.

To reproduce Linux containers on an arm64 host, build the measurement-only image
and cross-compile the two Go commands. Use the host's architecture for GOARCH:

```sh
docker build -t zenloop-measure:phase4 -f experiments/broker/Dockerfile experiments/broker
mkdir -p bin/broker-evaluation/linux-binaries
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build \
  -o bin/broker-evaluation/linux-binaries/integrated-probe ./experiments/broker/integrated
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go -C code/broker build \
  -o ../../bin/broker-evaluation/linux-binaries/zlc-broker ./cli
docker run --rm --init --network none \
  --mount type=bind,src="$PWD",dst=/repo,readonly \
  --mount type=bind,src="$PWD/bin/broker-evaluation",dst=/results \
  -e ZENLOOP_GO_VERSION="$(go version)" \
  zenloop-measure:phase4 python experiments/broker/integrated_measure.py \
  --valkey /usr/local/bin/valkey-server --output /results/my-phase4-linux \
  --worker /repo/bin/broker-evaluation/linux-binaries/integrated-probe \
  --service /repo/bin/broker-evaluation/linux-binaries/zlc-broker
```

The image pins Python and Valkey sources and adds psutil and GNU time solely for measurements;
it is not an SDK or deployment dependency. Fixture HTTP stays on loopback, Valkey
uses its private Unix socket, and the container needs no network during trials.
Temporary transcripts and Valkey data live in the container's `/tmp`.

Linux launches each worker through GNU time and samples the actual Go child PID.
This isolates the child's full-lifetime RSS from Python's inherited pre-exec RSS.
The small launcher is reported separately from SDK/runtime memory; its raw inherited
high-water counter is not charged to ZenLoop. Worker self-HWM, sampled Go RSS and
GNU time's post-exit child HWM all contribute to the SDK measurements. PID discovery follows
readiness, so early startup is covered by the worker's ready/exit high-water counters.

To investigate a selected failing workload, add `--profile` and filter with
`--providers`, `--modes` and `--scenarios`. CPU, allocation, heap and blocking
profiles appear under each trial's `profiles-*` directory. Keep diagnostics separate
from timing/RAM acceptance runs; no GC tuning or forced collection is used.
