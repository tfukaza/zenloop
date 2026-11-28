# Project agents

Zenloop Code runs agents from the Go ADK with definitions resolved for a working directory. A project can define the root agent's settings and provide named child agents. An agent definition supplies instructions and selects capabilities such as tools and skills.

Code discovers project inputs and resolves session settings, defaults, and agent-specific values before starting work. That produces the definition the ADK will run. A discovered child definition becomes available when the agent's configuration selects it. A child conversation starts when work is assigned to that child.

The project is the scope for configuration and file discovery. The session owns the resulting conversation. Two sessions in one project can share a working directory while retaining independent histories.

- [Code project configuration](../configuration.md)
- [ADK agents](../../sdk/architecture/agents.md)
