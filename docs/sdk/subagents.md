# Subagent execution

A subagent is a child session with its own agent definition, conversation, and result. The parent declares which definitions it can use. A child starts only when the model or host starts work with that definition.

The model can request a declared child to handle part of an assignment. The host can also prepare a team before starting work when it knows which children should participate. Each child keeps its own history, and related sessions share runtime resources such as the workspace and work limits.

Use messaging when the team needs to pass information between independently running sessions. The host still owns the lifetime of the session tree.

- [Agent messaging](architecture/messaging.md)
- [Build a team of agents](agent-team.md)
- [Deterministic agent teams](orchestration.md)
- [Session lifecycle reference](agent-lifecycle.md)
