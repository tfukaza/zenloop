# Phase 5A: Delivery configuration and explicit delivery

Status: implemented. See the current [messaging contract](../../public/adk/03-reference/03-runtime/10-message-delivery.md) for
SDK configuration and the [shared scope](../agent-messaging-plan.md).

SessionConfig.Delivery supplies construction-time limits and the static idle-wakeup
flag shared by its runtime agents. Delivery callbacks belong to each agent
definition and follow the existing Session.Update mechanism.
DeliveryLimits defaults to 32 messages, 4 MiB of bodies and 4 MiB of rendered text.
These limits are independent of QueueLimits, which bounds local operations. Zero
fields select defaults; negative fields fail construction. There is no legacy
QueueLimits fallback for broker delivery.

Agent.DeliverPending(ctx) commits one eligible batch to retained user-role history
without starting a task or invoking a model. It rejects active/editing/scheduling,
failed, stopped, deleted and closed agents. Zero means empty or deferred. Disabling
idle wakeups permits fully host-controlled insertion; independent arrivals can
still trigger enabled automatic scheduling.

AgentCallbacks.ShouldDeliver accepts or defers the whole reserved batch.
FormatDelivery returns user-role text; empty or over-budget text is rejected. Exported defaults support
composition. Each callback receives independent message and agent snapshots with
resolved limits, a reason, and the current task ID when applicable. Callbacks run
outside state locks, honor cancellation, and may not synchronously reenter the
same agent or broker. Captured application state remains host-owned.

History and enabled transcript logging commit before broker acknowledgment.
Formatting/logging failure retains the broker batch. Count reports messages saved
to history, including when broker finalization subsequently fails. Such an error
fails the agent and prevents blind retries; there is no cross-store exactly-once
transaction or automatic repair. Later provider failure does not requeue input.
Remote cancellation joins bounded reservation cleanup before returning, so SDK
deletion cannot race an outstanding abort. Unresolved abort cleanup fences the
remote client; caller cancellation is not a request to abandon owned cleanup.

Public SDK controls are exercised with deterministic fake models and real broker
reservations, including limits, deferral, snapshots, cancellation, shutdown joins,
transcript failure and post-save finalization failure.
