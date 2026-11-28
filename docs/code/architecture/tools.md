# Coding tools

Coding tools let an agent inspect a project, edit files, or run commands. Each tool exposes a defined operation. For example, a file reader returns selected content, while a search tool locates matches across files. Tools can return partial results that the agent can continue reading.

Code supplies a default inventory and lets the host or project choose what an agent can invoke. The agent's workspace view controls access to managed project files. Tool selection governs available operations. Operating-system permissions and any execution isolation govern what the tool process can reach.

- [Try the built-in tools](../builtin-tools.md)
- [Default coding tools reference](../coding-tools.md)
- [Command sandboxing](sandbox.md)
