# Runtime evaluation and observability

## Long-session runtime context evaluation

Run the existing [placement experiment](../../experiments/prompt-placement/README.md)
over 5-, 25-, and 100-task sessions with sparse and frequent catalog changes.
Separate text-only changes from native tool schema churn. Include warm hits,
idle gaps, revisits to older entities, and at least two real SDK compactions in
the 100-task workload.

Compare rewritten system metadata, retained records carried across compaction,
and a refreshed system baseline with and without model-directed discard. Keep
tooling, permissions, and workloads the same across cases.

- Check actual tool arguments and final state after renames, removals, and
  permission changes. Include a stale system baseline followed by a trusted
  update and a case where the model must rediscover a discarded record.
- Report total and per-success spend, cached input, latency, summary calls,
  rediscovery calls, retries, and failures. Record warm and cold cohorts
  separately.

The [implemented runtime context spec](../.archive/runtime-context.md) records
the projection design and the earlier short-run results.

## Provider tool retrieval

Run the [native tool retrieval matrix](../../experiments/native-tool-loading/README.md)
against live providers for correctness, cost, and latency. The existing matrix
has scripted coverage, and eligible direct Google models already default to
server retrieval. Use the OpenAI replacement benchmark for the live observations
already recorded.

## Observability and identities

- Review tracing and observability coverage as requirements become clearer. Use
  the [tracing measurements](../benchmarks/tracing/README.md) and the
  [original test design](../.archive/tracing-test-design.md) as reference points.
- Review word-based identity coverage against the requirements of agents, tasks,
  tools, and broker events. Start with the
  [readable identity measurements](../benchmarks/identity/README.md).
