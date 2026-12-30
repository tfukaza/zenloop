---
slug: sdk/architecture/sessions
---

# Sessions

A session runs one agent and keeps its conversation. A subagent runs in its own child session.

## Session configuration

When the host creates the root session, it configures resources and limits that apply across the session tree, such as a workspace, capability policy, and limits on concurrent subagent tasks.

## Tasks and turns

An agent can run several __turns__ within its session to complete an assigned __task__. By default, agents are programmed to consider a task as done when it has no more tools to call, implying there is no additional work to be done. After a task is finished, the session is paused, and the human or another agent can decide to assign a new task, terminate the session, or "hibernate" the session to resume later.

## Working context

Each session keeps its own task instructions and context window. A follow-up task in the same session can use the earlier messages.

[Session runtime](../../03-reference/03-runtime/01-session-runtime.md)
