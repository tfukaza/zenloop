# Agent telemetry

This package owns each agent's lifetime span and its task, model-call, and
tool-call totals. [Admission](../../admission.go) records terminal accounting
before a new task can start. [Teardown](../../lifecycle.go) publishes the totals
when the agent's span ends. The shared [tracing provider](../../tracing/)
dispatches spans and events.
