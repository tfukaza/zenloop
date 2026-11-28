# Readable identity measurements

Measured on macOS arm64, Apple M4, Go 1.27.3. These are local measurements with
fake models and isolated Valkey, not inference latency predictions. No new
runtime dependencies were added.

## SDK overhead

`BenchmarkLifecycleCallbacks` ran sequentially on the pre-change snapshot and
candidate, five samples of 100 iterations. Fixed iterations bound retained task
history. Foreground performs two model calls and one tool call per task;
background performs a direct tool invocation and completion draining on a stopped
agent. Both use unset lifecycle hooks and the local allocator.

| Workload | Before | After |
| --- | ---: | ---: |
| Foreground time, median | 29.3 µs | 35.5 µs |
| Foreground allocated bytes | 18,810 B | 20,667 B |
| Foreground allocations | 214 | 238 |
| Background time, median | 15.4 µs | 15.0 µs |
| Background allocated bytes | 13,730 B | 14,396 B |
| Background allocations | 94 | 102 |

Short runs show warmup and scheduling variation; the small background timing
difference is not evidence of a speedup. IDs, the final prompt identity section,
and public/native tool correlation have a measurable resource cost. Removing
redundant worker/cancellation registration inside already-owned model tasks
reduced the initial candidate's foreground allocations from 246 to 238.

## Allocation authority

The allocator keeps at most 32 unused IDs per cache and starts no permanent
worker. The word vocabulary has 16,384 triples, bounding the authority's counter
map independently of total issued IDs. Counters are retained intentionally.

| Workload | Median time | Allocated bytes | Allocations |
| --- | ---: | ---: | ---: |
| Process-local ID | 150 ns | about 100 B | about 6 |
| In-memory cached allocator, amortized over refills | 312 ns | 217 B | 6 |
| Cold 32-ID in-memory batch, returning first ID | 7.68 µs | 6,069 B | about 150 |
| Garden durable reservation of 32 IDs | 4.09 ms | 47,377 B | 401 |
| Garden cached allocator, amortized per ID | 152 µs | 1,713 B | 15 |

Garden measurements include the Unix HTTP transport, actual durable disk sync,
server allocations in the same benchmark process, and counter-map warmup.
They are not cache-hit latency or isolated client memory measurements. The cached
Garden benchmark asserts one reservation RPC per 32 allocations. Dropped-reply
recovery and cancellation are correctness tests, not included in timing claims.

## Provider correlation

For 128 retained native tool exchanges, request-only public/native correlation
measured about 10.8 µs, 45,520 B, and 131 allocations. The unnormalized native
adapter fast path remains allocation-free at about 0.59 µs; normal SDK histories
need correlation. Reusing the emptied per-batch mapping removed redundant map
allocations from the initial implementation (396 down to 131).

Full provider serialization timings were collected with other development work
running and are not used to claim a speed improvement. Native replay bytes remain
shared and immutable; no per-session correlation registry retains deleted calls.

## Reproduce

```sh
go test ./sdk -run '^$' \
  -bench '^BenchmarkLifecycleCallbacks/(foreground|background)/unset$' \
  -benchtime=100x -count=5 -benchmem
go test ./sdk/wordid -run '^$' -bench BenchmarkAllocator -benchmem
ZENLOOP_TEST_VALKEY_BINARY=/absolute/path/to/valkey-server \
  go -C code/broker test -run '^$' -bench BenchmarkIdentity -benchmem
```

Development artifacts are under ignored `bin/identity-review/`: the baseline
snapshot, lifecycle comparisons, allocator measurements, provider measurements,
and validation logs. Compare the same workload/toolchain and run timings
separately from race instrumentation and other checks.
