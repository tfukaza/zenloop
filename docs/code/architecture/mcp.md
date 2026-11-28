# MCP tools

The Model Context Protocol (MCP) lets Code use tools supplied by an external server. Code acquires the server's catalog and applies the agent's capability policy to the discovered tools.

Deferred exposure lets an agent search available tool names and descriptions before loading specific schemas into model context. Once a schema is loaded, the tool can be called in a later tool batch. Loading is scoped to the invoking agent.

Code can connect to the server from the host or use an isolated deployment. The deployment controls where the server runs and which resources it can access.

- [MCP configuration reference](../mcp.md)
- [Gateway-backed MCP connectors](../mcp-connectors.md)
