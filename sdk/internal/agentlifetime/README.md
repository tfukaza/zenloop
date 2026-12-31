# Agent lifetime

A lifetime ties one agent's cancellation context to its in-flight operations
and cleanup signal. [Session construction](../../session.go) derives it from
the runtime or parent. [Teardown](../../lifecycle.go) fences new work, cancels
and joins it, then signals completion.
