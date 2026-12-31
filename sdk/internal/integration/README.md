# SDK integration tests

These suites use the public SDK with scripted models and local fixtures.

| Suite | Coverage |
| --- | --- |
| [Agent](agent/) | Definition validation, snapshots, and model selection. |
| [Lifecycle](lifecycle/) | Startup, shutdown, cleanup, and waits. |
| [Subagents](subagents/) | Child creation, parallel runs, fork recovery, and limits. |
| [Scheduler](scheduler/) | Runtime wakeup workloads and joining idle delivery on shutdown. |
| [Delivery](delivery/) | Inbox claims, callbacks, delivery limits, and acknowledgement. |
| [Conversation](conversation/) | Context editing, images, and persistence. |
| [Tools](tools/) | Tool binding, background tools, workspace scope, and resource reloads. |
| [Observability](observability/) | Tracing, session observations, prompts, and callbacks. |

[Test fixtures](testkit/) provide models, brokers, and tracing processors for
the suites. Tests that exercise private state and failure points live in the
owning package.
