# Tool containers

A managed tool container runs supported tools on behalf of Code. Code keeps the agent loop, provider connections, and model credentials in the host process. It sends tool calls to a worker inside the container. The worker uses its own execution context and the mounted project.

Each top-level session or run owns a container scope. Related work can share that scope. The worker serves tool calls while the scope is active, and Code removes the container when the scope closes. Changes to the mounted checkout persist on the host.

The managed tool container runs without external network access. An MCP server can run inside it over standard I/O. A separately configured gateway-backed connector can reach its gateway from a different container that has no project mount.

| Placement | Work it contains |
| --- | --- |
| Command sandbox | A selected command or script invocation |
| Managed tool container | A session's supported coding tools |
| Whole-application isolation | Code itself, including the agent runtime |

- [Container deployment](../deployment-container.md)
- [Gateway-backed MCP connectors](../mcp-connectors.md)
- [Tool call workers reference](../../sdk/tool-workers.md)
