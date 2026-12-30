# Benchmarks

| Benchmark | What it measures |
| --- | --- |
| [Callbacks and scheduling](callbacks/README.md) | Scheduler throughput, callback overhead, burst behavior, and teardown. |
| [Readable identities](identity/README.md) | SDK allocation overhead, ID generation, and provider correlation. |
| [Large payloads](large-payloads/README.md) | Repeated decoding, compaction, and response parsing with large inputs. |
| [MCP](mcp/README.md) | CLI binary size, client heap, and allocation cost as tool catalogs grow. |
| [Messaging](messaging/README.md) | Broker and queue costs, traffic patterns, and delivery overhead. |
| [Pagination](pagination/README.md) | Resource costs of file-tool pagination strategies. |
| [Resource use](resource-usage/README.md) | Baseline workloads, allocation profiles, and successive SDK optimization passes. |
| [Shared text storage](shared-text-storage/README.md) | History and request heap, message admission, encoding time, and allocations. |
| [Tracing](tracing/README.md) | Trace processor overhead and exporter outage behavior. |

The [experiment index](../../experiments/README.md) lists the benchmark runners
and additional experiment reports. Some studies refer to raw artifacts generated
locally under \`bin/\`.
