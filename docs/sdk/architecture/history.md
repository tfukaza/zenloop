# Session context

The conversation history records the messages and tool results a session has accumulated. Before a model call, the runtime prepares the working context from that history, instructions, and the tools available for the call.

Applications can enable compaction to keep the working context usable as the conversation grows. A compaction policy can replace older context with a shorter representation. The next model call sees the resulting context. An optional transcript serves a separate purpose by recording the original events for inspection.

The session owns its working context. Callers can inspect immutable values without taking ownership of the underlying history.

- [Work with a session](../session-guide.md)
- [Conversation history reference](../immutable-model.md)
- [Context compaction reference](../compaction.md)
