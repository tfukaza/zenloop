# Agents

An agent is a reusable definition of how an assistant should work. It describes the assistant's role, selects a model, and gives it instructions. It can also register tools, assign skills, restrict capabilities, and declare definitions for child agents.

The Go application assembles the definition. When it opens a session, the ADK snapshots the definition graph. The session owns the resulting conversation and execution state. Multiple sessions can start from one definition with independent histories. Model clients, tool implementations, and state captured by callbacks can still be shared by the application.

A tool is the smallest piece of executable behavior you can give an agent. A skill supplies instructions or resources for a kind of work. An agent can start with instructions and a model, then add either as its work requires.

- [Tool execution](../tools.md)
- [Skills](skills.md)
- [Your first SDK agent](../first-agent.md)
