# Tracing performance

## Performance evaluation

`experiments/tracing/benchmark` is a deterministic synthetic workload with disabled,
JSON, OTel, and combined modes. It performs no inference. Run its receiver in a
separate process to avoid charging receiver CPU to the agent:

```sh
go build -o /tmp/tracing-benchmark ./experiments/tracing/benchmark
/tmp/tracing-benchmark -receiver 127.0.0.1:14318
# In another terminal:
OTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:14318 \
  /tmp/tracing-benchmark -mode both -rate 1000 -seconds 10
```

The benchmark reports process CPU as a percentage of one core, allocations, and
retained heap. Measure RSS separately with operating-system tools. The receiver is
an OTLP test sink, not a production Collector. Measure real Collector/backend costs
separately. Metadata workload results do not predict payload-capture or outage costs.

### Local benchmark results

Measured on Apple M4/macOS with Go 1.27.3 and OTel SDK 1.47.0. Each healthy case is the median of three two-second samples after warm-up. A synthetic operation has eight metadata attributes and byte-count measurements. The combined payload case adds a captured 4 KiB field. Same-binary comparisons exclude code-size and production Collector costs.

| Rate | Mode | CPU (% of one core) | Median RSS (MiB) | Retained heap (MiB) |
| --- | --- | ---: | ---: | ---: |
| 0/s | disabled | 0.00 | 16.6 | 0.53 |
| 0/s | json | 0.00 | 17.4 | 0.55 |
| 0/s | otel | 0.04 | 24.5 | 2.55 |
| 0/s | both | 0.03 | 24.5 | 2.57 |
| 100/s | disabled | 0.14 | 16.6 | 0.53 |
| 100/s | json | 0.35 | 17.6 | 0.55 |
| 100/s | otel | 0.68 | 24.7 | 2.53 |
| 100/s | both | 0.96 | 25.1 | 2.55 |
| 1000/s | disabled | 0.12 | 16.6 | 0.53 |
| 1000/s | json | 0.82 | 20.6 | 0.55 |
| 1000/s | otel | 3.57 | 28.6 | 2.54 |
| 1000/s | both | 4.08 | 30.0 | 2.55 |
| 1000/s | both + 4 KiB | 4.96 | 36.41 | 2.55 |

The HTTP 503 outage checks each ran one sample: both clients still emitted 2,000 operations in two seconds. Final flush consumed its five-second deadline and reported export failures. Peak RSS was 32.4 MiB (0 payload bytes), 37.0 MiB (4096 payload bytes). These short checks establish deadline behavior and observed memory, not a long-running memory bound. Outage CPU percentages use the longer wall interval including flush and are not comparable to healthy emission CPU.

Raw samples and methodology are in [tracing-benchmark-results.json](../../../experiments/tracing/tracing-benchmark-results.json). Reproduce with `python3 experiments/tracing/tracing_bench.py`; use `--outage-only --samples 1` for bounded failure checks. The harness bounds startup, flush, shutdown, and child-process runtime.
