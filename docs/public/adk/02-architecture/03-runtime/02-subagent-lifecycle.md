---
slug: sdk/architecture/subagent-lifecycle
---

# Subagent lifecycle

A parent delegates an assignment to a named subagent. The host can prepare a child session before starting work, or the parent agent can spawn a declared child during a task. A separate session gives the child its own conversation and lets its work overlap with the parent's.

## Inheritance

The root sets shared resources such as the workspace, messaging backend, and team work limits. Child sessions share those resources under the root's capability policy. A child can inherit its parent's provider client registry. Its instructions and capability selection come from its own definition, so a reviewer can have a narrower role than the lead.

## Completion

The SDK records the child's final answer in the direct parent's conversation. `wait_agent` lets a parent join a child explicitly. Run-scoped child work stops when the launching run ends. Session-scoped child work can continue after that run finishes.

A child configured to close or delete itself retires while it waits for the parent to record its answer. The completed run is already over, and the child refuses new work during retirement. The default keeps the child idle for further instructions.

Closing a child closes its descendants and releases their work. Closing the root joins the whole tree before releasing shared resources. This lets the host retire a specialist while keeping the rest of the team active.

[Agent teams reference](../../03-reference/04-agent-teams.md)
