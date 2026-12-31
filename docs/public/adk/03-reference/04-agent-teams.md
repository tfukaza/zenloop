---
slug: sdk/agent-team
api: sdk
---

# Agent teams

The host starts one root task and prints its final answer. The lead is instructed to spawn both specialists before waiting, allowing their reviews to overlap. Delegation is model-driven. The child sessions share the root’s runtime resources and keep independent conversations. See [Deterministic agent teams](../04-guides/01-deterministic-agent-teams.md) for advanced host-controlled orchestration.

## Team APIs

| API | Behavior |
| --- | --- |
| `Agent.Subagents` | Declares which child definitions the parent can spawn. |
| `Session.PrepareChildren` | Creates child sessions for the host to start explicitly. |
| `spawn_agent` | Starts a declared child from a model tool call. |
| `Session.Wait` | Returns a result after the target and its participating descendants settle. |

[Read the runnable Go example](../../../../sdk/examples/team/main.go).

<!-- go:example -->
