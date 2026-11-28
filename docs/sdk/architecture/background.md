# Background execution

Tool execution normally contributes its result to the current turn. A tool permitted to run in the background can return a work handle before the operation finishes. The runtime owns the work behind that handle, tracks its completion, and applies the configured delivery rules.

Background work can overlap later model calls. An agent can wait for or cancel work through its available controls. A caller's decision to stop waiting leaves the work running unless it is explicitly canceled or the owning lifecycle ends.

The runtime applies work limits across related sessions. The host should account for that shared capacity when several agents can start work concurrently.

- [Work with a session](../session-guide.md)
- [Background work reference](../background-work.md)
