# Build a team of agents

The host starts one root task and prints its final answer. The lead is instructed to spawn both specialists before waiting, allowing their reviews to overlap. Delegation is model-driven. The child sessions share the root’s runtime resources and keep independent conversations. See [Deterministic agent teams](orchestration.md) for advanced host-controlled orchestration.

[Read the runnable Go example](../../sdk/examples/team/main.go).

<!-- go:example -->
