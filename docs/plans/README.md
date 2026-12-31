# ZenLoop roadmap

ZenLoop is a headless Go agent runtime with a separate coding harness and an
optional Code broker.

| Plan | Open work |
| --- | --- |
| [SDK package boundary audit](go-test-organization.md) | Record public SDK contracts and the internal owners of identity, prompts, tool replay, workspace views, and schema derivation. |
| [Code workspace](code-workspace.md) | Editing and withdrawal for queued messages and backend follow-ups for interrupted workflows and streaming. The native macOS client is deferred. |
| [Agent capabilities and messaging](agents-and-messaging.md) | Deferred and inline subagents, MCP exposure, agent definitions and tools, and declarative team messaging. |
| [OpenRouter Responses and hybrid tool discovery](tool-discovery.md) | Cut over OpenRouter to Responses, then add developer-defined hybrid discovery across four providers. |
| [Runtime evaluation and observability](runtime-evaluation.md) | Long-session compaction and cache measurements, live provider tool retrieval, tracing, and identity coverage. |
| [Deployments and isolation](deployments-and-isolation.md) | Live deployment qualification, stronger isolation options, and cross-framework interoperability. |

See the [archive](../.archive/README.md) for implemented phases and superseded
designs.
