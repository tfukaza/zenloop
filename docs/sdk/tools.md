# Tool execution

A tool is an operation an agent can ask the application to perform. The definition tells the model what the operation does and describes its inputs. The implementation executes the operation and returns a result. It can return structured data for callers, content for the conversation, or both.

The application registers tools and decides which ones an agent may invoke. The ADK validates calls and applies the execution policy. Each invocation receives access to its allowed resources and a cancellation context. The application can share one implementation across agents and is responsible for protecting any shared state.

Some tools are advertised immediately. Deferred tools can be discovered by name or description and loaded when needed. Loading exposes the tool to the model for a later call.

- [Add a tool](tool-assistant.md)
- [Tool code generation](tool-generation.md)
- [Deferred tool discovery reference](deferred-tools.md)
