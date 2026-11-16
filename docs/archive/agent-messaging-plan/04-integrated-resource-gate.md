# Phase 4: Integrated resource gate

> Historical report: the fixed 32 MB RAM target and acceptance gate are retired. Zenloop has no process RAM cap.

Status: implemented and evaluated with independently reviewed tests and code.
All 792 accepted trials have valid correctness evidence; the RAM gate fails for
heavier workloads. See the [resource report](../zengarden-integrated-evaluation.md).

This phase measures the real SDK, provider adapters, retained context, tools, and
broker delivery together. It adds no public SDK API. Configuration remains typed
Go values, messaging remains optional, and replacement implementations cut over
completely without compatibility layers.

Inspired by [Kaleado/nqueue](https://github.com/Kaleado/nqueue) and
[Kaleado/nchat](https://github.com/Kaleado/nchat); independently implemented in Go.

## Workloads

Each platform runs 132 cases three times: four providers × three backends × the
eleven profiles below. Linux containers and native macOS are independent gates.
All backend modes link the same four adapters. A separate fixture process serves
local native HTTP responses with synthetic credentials; no inference is performed.

| Profiles | Processes × agents | Work |
| --- | --- | --- |
| Idle (three) | 1 × 1/8/32 | Twelve seconds after readiness |
| History (two) | 1 × 8 | One/four active agents, each completing 50 prompt/tool/completion exchanges |
| Burst | 1 × 8 | Four active agents; block first tools, queue both body sizes, then release |
| Logging | 1 × 8 | Four active agents, 50 exchanges with disk transcripts |
| Scale (two) | 2/8 × 4 | One active agent/process; history and bursts, remote traffic crosses processes |
| Sparse | 8 × 4 | Six 16 KiB publications, five seconds apart over thirty seconds |
| Fanout | 1 × 32 | Thirty-two broadcasts at each body size into actual SDK histories |

Each exchange executes one deterministic tool returning exactly 4096 text bytes,
followed by completion: 100 ordinary generation requests and 200 history messages
per active agent before broker additions. Each tool-calling response includes
1024 bytes of opaque native replay. Mercury's field is opaque assistant data, not
a claim of thought-signature support. All previous native blocks, unknown fields,
precise integers, tool calls/results and input prefixes are checked on every request.

Bursts contain 32 messages per recipient at each of 1 KiB and 16 KiB: sixteen
urgent and sixteen normal. Both sizes queue behind the same first tool; this does
not double the 50-exchange workload. The remote burst also rewrites AOF while data
is pending. Embedded processes each use a local broker; they do not pretend to
provide cross-process communication. Disabled trials retain no broker messages.

Messages are consumed by the SDK at its supported task/turn boundaries. The probe
uses existing registration handles for subscriptions; it does not add a second raw
consumer. Observation notifications establish that broker arrivals reached provider
requests before final history checks. Work prompts use ordinary Submit admission,
which avoids a readiness-check/Start race without retries or status polling.

## Measurements and acceptance

Record startup, idle, active work, retained-history idle and shutdown separately.
Keep each client's OS exit high-water RSS, self-reported high-water RSS and sampled
RSS; the largest value must be **below 32,000,000 bytes** in every repetition.
Never average processes or repetitions to pass the target. Invalid workloads are
excluded from performance distributions and invalidate the gate.

Record allocations, goroutines, CPU, file descriptors, provider TCP and broker Unix
connections, available disk I/O, publication latency and the first provider request
containing each delivery. Delivery latency includes fixture decoding/validation.
Shared ZenGarden, Valkey, rewrite children and fixture resources remain distinct.
Report simultaneous aggregate RSS instead of summing independent peaks. Linux
container memory includes page cache and driver resources and is not process RSS.

No forced GC, GC tuning, relaxed durability, history truncation or inference is used.
Profiles run separately from the gate. Smoke runs, selected matrices, shorter work,
fewer repetitions and profiled trials cannot claim full-gate compliance. Sampled
resource counters retain their platform limitations; six sparse publications do not
justify tail-percentile claims.

## Implementation and review

Correctness tests precede production changes and receive independent test review.
A separate reviewer checks implementation and measurement evidence. Exact request,
history and receipt assertions reject missing, duplicate or unintended deliveries.
Tests also protect urgent/tool-result ordering, normal task boundaries, cancellation,
local-only fixture routing, concurrent agent scripts and process cleanup on failure.

Profile failures before optimizing. Keep only focused measured improvements that
preserve behavior and ownership; record baseline and candidate binaries and results.
Remaining failures stay visible and block an unconditional RAM-compliance claim.
No team configuration, messaging tools, network transport, A2A or process restoration
is added through this resource phase.
