# Phase 5B: Idle wakeup policy

Status: implemented. Existing event-driven scheduling is extended rather than
replaced. See [delivery configuration](03-explicit-delivery.md) and the current
[messaging contract](../../public/adk/03-reference/03-runtime/10-message-delivery.md).

Idle inbox wakeups default to enabled. SessionConfig.Delivery.DisableIdleWakeup
suppresses only broker-triggered idle task admission. Active task boundaries,
explicit starts, submitted operations and background completions still work.
ShouldWake can suppress an eligible idle batch; DefaultShouldWake permits it.
Explicit DeliverPending bypasses wake policy while retaining ShouldDeliver.

At idle, policy and history insertion happen under the scheduling reservation
before task admission. Deferral creates no task and makes no provider request.
Successful insertion retains continuation if task capacity is temporarily full.
New arrivals during a callback remain visible through a notification generation;
unrelated agents' wakeups do not repeatedly reconsider deferred input.

Urgent messages enter after complete tool-result batches and before subsequent
model requests. Normal messages enter at task-start and completion boundaries.
Order within each urgency lane is preserved. No in-flight work is interrupted.

Deferred input is reconsidered at a new arrival, the agent's next eligible
boundary, or an explicit delivery check. Application-state changes alone do not
wake it. Reserved idle delivery uses a short-lived owned worker so one agent's
callback cannot block another agent. No polling, retry timer, queue cache or
persistent idle delivery worker is added.
WaitIdle can settle with deferred or suppressed broker messages still pending.
Failed/stopped agents never restart automatically.

DeliveryCommitted, DeliveryDeferred and WakeSuppressed events omit bodies and
report their boundary and batch sizes where known. Static disabled-wake events
have zero batch sizes because no queue read occurs. SchedulingFailed reports
idle delivery errors; task-boundary errors fail the existing task. Deliberate
reservation deferral is not an SDK failure, although broker observers can see an
aborted save reservation.
Consume commit/abort sends no artificial arrival notification, avoiding remote
deferral loops. Actual arrivals and channel lifecycle notifications remain enabled.

Tests gate model calls, complete tool batches, policies and lifecycle cleanup to
exercise missed wakeups, deferral, capacity, cancellation and shutdown races.
