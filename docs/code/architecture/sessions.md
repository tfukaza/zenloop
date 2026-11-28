# Code sessions

A Code session runs the resolved project agent and stores its conversation state. The CLI can run a task directly. The optional browser workspace uses a Code server process for each project, where that process can host several independent sessions.

Sessions that open the same project share its files. They keep separate conversation histories, so an edit by one session can affect what another sees on disk without adding anything to its conversation.

Code can save supported sessions and restore them for another task. Code owns the saved state and reconnects the resolved project bindings on restore. The ADK still owns live execution within a session.

- [Run your first coding task](../first-task.md)
- [CLI command reference](../usage.md#save-and-continue-a-session)
- [ADK sessions](../../sdk/architecture/sessions.md)
