# Model selection

The model supplies the agent's next response. The ADK presents the model with instructions, the current conversation context, and descriptions of the tools the agent can call. A response can contain a message, tool calls, or both.

A provider client owns the connection and authentication. A model selected from that client owns generation settings. The application can reuse one client across several model selections. The ADK runs the model through a common interface, and each adapter handles its provider's supported features.

The application can require a structured result when a downstream caller needs data with a defined shape. The ADK validates the submitted result against the configured schema before completing the task.

- [Configure a model](../model-guide.md)
- [Provider model reference](../reasoning-providers.md)
- [Structured results reference](../structured-results.md)
