# Experiments and benchmarks

Run commands from the repository root. Experiments with Go sources build in the
root ZenLoop Code module. Package-level Go benchmarks run alongside their tests
with `go test -bench`.

Browse measurement reports and summary data in the [benchmark index](../docs/benchmarks/README.md).

| Directory | What it measures |
| --- | --- |
| [bench](bench/) and [benchagent](benchagent/) | Cross-harness resource comparisons and their native ZenLoop adapter |
| [broker](broker/RESOURCES.md) | SDK and broker resource use, queue costs, and traffic |
| [cache-keepalive](cache-keepalive/README.md) | Provider prompt-cache lifetime |
| [compaction](compaction/) | Continuous history and compacted history on the same scripted tickets |
| [messaging](messaging/README.md) | Prototype embedded and Valkey messaging backends |
| [native-tool-loading](native-tool-loading/README.md) | Native tool retrieval, catalog updates, and retained discovery across compaction |
| [pagination](pagination/README.md) | Pagination strategies and production tool resource costs |
| [prompt-placement](prompt-placement/README.md) | OpenAI cache, cost, and latency for system metadata and notice placement |
| [search](search/README.md) | Search workloads and resource use |
| [swebench](swebench/README.md) | SWE-bench coding pilot |
| [tool-discovery](tool-discovery/README.md) | Schema delivery and tool discovery |
| [tracing](../docs/benchmarks/tracing/README.md#performance-evaluation) | Tracing overhead and exporter outage behavior |

Initialize the benchmark submodule with `git submodule update --init experiments/bench`.
Install its dependencies from inside `experiments/bench/` using the
[setup instructions](bench/README.md#setup), then run from the repository root:

```sh
sh experiments/scripts/bench.sh list
sh experiments/scripts/bench.sh run --scenario startup,context-ramp,tool-loop --repeats 3
sh experiments/scripts/bench.sh validate
```

Use `sh experiments/scripts/bench-comparison.sh [fresh-run-label]` for the full 72-trial
comparison and executable-size inventory. Results and reports are under
`experiments/bench/results/` and `experiments/bench/reports/`.

Run the compaction experiment's scripted qualification with
`go run ./experiments/compaction --qualify`. It uses a loopback provider and
reports both arms without credentials.
