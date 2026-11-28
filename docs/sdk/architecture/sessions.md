# Sessions

A session is one running conversation based on an agent definition. It owns the resolved configuration, message history, and execution state. A root session establishes a runtime with resources such as the working directory and work limits. Related sessions can share those resources while keeping separate conversations.

A task starts when the session admits an assignment. The runtime prepares the context, requests a model response, runs any tool calls, and feeds the results back into the conversation. A task can involve multiple model requests before it reaches a final result. The session can admit follow-up tasks after that work settles.

Waiting observes the result or state of the work. Closing a session shuts down its subtree and joins cleanup. The host owns this lifecycle. It can also observe progress or change configuration through the runtime's operation queue.

- [Conversation history](history.md)
- [Work with a session](../session-guide.md)
- [Session runtime reference](../session-agent-design.md)
- [Session lifecycle reference](../agent-lifecycle.md)
