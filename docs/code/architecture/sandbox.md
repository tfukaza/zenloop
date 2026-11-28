# Command sandboxing

Code normally runs selected shell tools with the permissions of its process. An explicitly configured command sandbox changes where a particular shell or script invocation runs. The selected backend determines what files, network access, and execution resources that invocation receives.

A command sandbox applies to the invocation it launches. The Code host still owns the agent runtime, model connections, and any tools that execute in the host process. Operators can use an external sandbox when the entire application needs an isolation boundary.

A managed tool container is a separate placement choice. It hosts a set of tools for an owning session or run instead of creating a sandbox for one command at a time.

- [Sandbox execution reference](../sandbox-execution.md)
- [Tool containers](containers.md)
