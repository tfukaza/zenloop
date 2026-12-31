# Scheduler

The scheduler coalesces wakeups, runs hibernation ticks, and notifies idle
waiters. Its eligibility policy decides whether an agent can process queued
work. [SDK admission](../../admission.go) still owns reservations and the
transition from delivery to an admitted run. [Scheduler scenarios](../integration/scheduler/)
cover shutdown and the benchmark workload.
