# Experiments and benchmarks

Run commands from the repository root. Experiments with Go sources build in the
root Zenloop Code module. Package-level Go benchmarks run alongside their tests
with `go test -bench`.

| Directory | What it measures |
| --- | --- |
| [bench](bench/) and [benchagent](benchagent/) | Cross-harness resource comparisons and their native Zenloop adapter |
| [broker](broker/RESOURCES.md) | SDK and broker resource use, queue costs, and traffic |
| [cache-keepalive](cache-keepalive/README.md) | Provider prompt-cache lifetime |
| [messaging](messaging/README.md) | Prototype embedded and Valkey messaging backends |
| [pagination](pagination/README.md) | Pagination strategies and production tool resource costs |
| [search](search/README.md) | Search workloads and resource use |
| [swebench](swebench/README.md) | SWE-bench coding pilot |
| [tool-discovery](tool-discovery/README.md) | Schema delivery and tool discovery |
| [tracing](../docs/sdk/tracing.md#performance-evaluation) | Tracing overhead and exporter outage behavior |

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

Unfinished probes are under `_drafts/`.
