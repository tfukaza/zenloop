# Execution tracing

Tracing records activity such as model requests, tool calls, and work performed by a session. A trace relates those operations so an application can follow an assignment through model calls, tool execution, and child work.

The runtime emits native records. The application selects processors that store or export them and configures which content is recorded. An operator can use timings and failure information to investigate slow work or locate the operation that failed.

- [Agent tracing reference](../tracing.md)
