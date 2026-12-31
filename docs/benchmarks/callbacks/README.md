# Callback and scheduler measurements

The callback redesign improves delivery isolation, with measurable overhead in
short fake-model workloads. A blocked delivery callback no longer stalls other
agents. These measurements do not demonstrate a throughput improvement or
unchanged RAM use.

## Controlled scheduler workload

[`BenchmarkScheduler`](../../../sdk/internal/integration/scheduler/scheduler_bench_test.go) runs 1, 8, 32, or 128 child
workers and one stopped coordinator: total agents are **N + 1**. The coordinator
performs one canceled setup model call, then only retains child completions.
Each measured burst delivers one message to every child and waits for inference,
task completion, and scheduler draining. Assertions require exactly **N model
calls and N admitted tasks per burst**, with no further coordinator tasks.

Construction, initial tasks, and child-history resets are outside the timer.
Completed tasks and coordinator completion history remain retained intentionally.
Comparisons therefore use a fixed **20 iterations**, repeated three times, rather
than duration-based calibration. Idle cases measure `WaitIdle` with no new work.
Callbacks are unset. No provider API, networking, or inference latency is involved.

Measured on Apple M4, Darwin/arm64, Go 1.27.3, with the benchmark process using 10
logical processors. Baseline and candidate run sequentially with the same fixture.
The baseline is the local snapshot made before the callback changes; the candidate
includes the complete callback redesign and temporary scheduler workers.

## Burst results

Values are the medians of three samples; one operation is one whole burst.

| Child workers | Time baseline → candidate | Bytes/op baseline → candidate | Allocs/op baseline → candidate |
| --- | --- | --- | --- |
| 1 | 19.4 → 30.2 µs | 9,018 → 9,710 | 113 → 118 |
| 8 | 73.7 → 101.1 µs | 71,909 → 77,809 | 857 → 907 |
| 32 | 239.0 → 392.2 µs | 274,598 → 305,714 | 3,309 → 3,512 |
| 128 | 978.8 → 1,444.3 µs | 1,089,221 → 1,226,586 | 13,125 → 13,858 |

Temporary worker dispatch, additional synchronization, and the complete lifecycle
implementation contribute to the difference. This comparison does not isolate
individual changes or measure application-supplied callback work. Earlier runs
with an active coordinator allowed timing-dependent parent task batching; those
results are not used for the table.

## Retained resources and teardown

- Idle `WaitIdle` allocates **0 bytes and 0 objects** in both versions.
- Live goroutine deltas are **N + 2** before and after bursts in both versions:
  existing inbox watchers plus the session scheduler. There is no permanent
  additional scheduler goroutine per agent.
- All 24 full-teardown measurements per version returned to the starting
  goroutine count after closing the session and broker.
- With 128 workers, median live heap after 20 bursts was **3.882 → 3.857 MB**.
  This includes intentionally retained tasks and coordinator history. The idle
  case at that count was **0.486 → 0.507 MB**.
- After full teardown and GC, the 128-worker burst cases retained median deltas
  of **32.6 → 25.2 KB** over their initial sample. Runtime caches, testing state,
  and outstanding fixture cleanup contribute to these process-wide deltas;
  they are not proof that every retained byte belongs to the SDK.
- The complete benchmark process used **0.34 user + 0.12 system seconds** in the
  baseline and **0.58 + 0.22 seconds** in the candidate. Peak RSS was
  **22.7 → 24.7 MB**. These totals include setup, teardown, and resource sampling.

Heap and stack deltas follow explicit GC, but stacks and runtime caches are reused
between scenarios. Three samples and very short synthetic tasks provide limited
precision. No memory-leak or application-latency conclusion follows from a small
difference between these medians.

## Unset callbacks and installed no-op hooks

A separate sequential baseline/candidate run used five samples of the existing
core benchmarks (`-benchtime=200ms`). With hooks unset, ordinary ten-task harness
rounds retained **519 allocations/op** without transcript logging and **626** with
logging. A 32 KiB tool result retained **34 allocations/op**, including after 100
capability updates. Delivery formatting retained **one allocation/op**. These
paths did not gain per-call snapshot allocations merely from exposing more hooks.

`BenchmarkLifecycleCallbacks` compares the candidate with hooks unset against
installed no-op task/model/tool hooks. Each sample runs exactly 100 iterations,
with three samples. A foreground iteration performs two model calls and one tool;
a background iteration performs one direct tool call and drains its completion
on a stopped agent, with no model calls. Setup and history resets are excluded.

| Path | Bytes/op unset → no-op | Allocs/op unset → no-op |
| --- | --- | --- |
| Foreground | 18,971 → 20,991 | 215 → 236 |
| Background | 13,737 → 27,993 | 94 → 106 |

Installed hooks require owned input/result snapshots. Background snapshots include
the growing retained-work roster; this sample intentionally retains 100 handles,
so its bytes/op is a workload average, not a constant per-hook cost. Very short
foreground timing samples were dominated by warmup/scheduling variation and even
made no-op hooks appear faster; they do not support a speedup claim. Background
medians were 14.6 → 17.2 µs. No application callback work is included.

## Reproduction

Use the same benchmark source and toolchain in both checkouts. Run sequentially;
do not mix timing with race tests or other benchmarks.

```sh
go test -c -o /tmp/zenloop-sdk.test ./sdk/internal/integration/scheduler
/usr/bin/time -l /tmp/zenloop-sdk.test \
  -test.run '^$' -test.bench '^BenchmarkScheduler$' \
  -test.benchtime=20x -test.count=3 -test.benchmem
```

`/usr/bin/time -l` is the macOS resource report; Linux uses `/usr/bin/time -v`.
The benchmark itself reports model/task counts, heap/stack deltas, and goroutine
counts. The local ignored directory `bin/callback-review/` retains
`baseline-scheduler-controlled.txt`, `candidate-scheduler-controlled.txt`, and
matching `*-resources.txt` files for this run. Those artifacts are not required
to reproduce the workload.

For candidate-only callback snapshot overhead:

```sh
go test ./sdk -run '^$' -bench '^BenchmarkLifecycleCallbacks$' \
  -benchtime=100x -count=3 -benchmem
```
