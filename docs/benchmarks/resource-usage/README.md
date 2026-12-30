# SDK resource benchmarks

- [Resource baseline](resource-baseline.md) records 168 deterministic trials
  across idle agents, history growth, tool calls, and message traffic. The
  [JSON summary](resource-baseline-summary.json) includes workload and build
  provenance.
- [Optimization analysis](resource-optimization-analysis.md) identifies the
  allocation and CPU costs that the baseline exposed.
- [Optimization results](resource-optimization-results.md) covers the first
  measured changes to history preparation, request encoding, and remote queues.
- [Final optimization pass](resource-optimization-final.md) covers the immutable
  SDK cutover, file search, transcript writes, and provider serialization.

See the [resource suite](../../../experiments/broker/RESOURCES.md) for commands
and workload definitions.
