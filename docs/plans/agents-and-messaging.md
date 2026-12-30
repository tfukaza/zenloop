# Agent capabilities and messaging

## Deferred subagent capabilities and MCP exposure

### Deferred subagent activation

- Distinguish startup-active subagents from assigned definitions that require
  activation. Resolve Markdown, YAML, and Go recipes into the same named catalog.
- Expose both groups as read-only definitions at `agents://<name>/AGENT.md`.
  Let agents browse assigned definitions with `read`, `glob`, and `search`.
- Add an opt-in `load_agent` tool. Activate an exact name after the current tool
  batch. Verify per-agent visibility, idempotence, same-batch spawn rejection,
  and revocation on reload. Existing children retain their prepared definitions.

### Inline subagent definitions

- Extend `load_agent` with an inline definition option. Validate name,
  description, instructions, and all capability references against the host's
  session policy before publishing.
- Decide whether to grant authority to select capabilities outside the creator's
  own assignment. The original proposal allows it within session policy.
- Use the same activation boundary and read-only catalog. Exercise competing
  names, invalid references, repeat loads, cross-agent visibility, and cleanup.

### MCP exposure follow-ups

Code already attaches servers per agent through `mcp_servers` with a server-level
exposure mode and an optional tool allowlist. Resource and prompt helpers remain
scoped to attached servers and take a server argument. Decide whether individual
tools need to override their server's exposure mode and whether helpers should
have server-bound names. This would revise the
[current MCP contract](../public/code/03-reference/03-tools/02-mcp-configuration.md).

Revisit connector refresh for running agents, human input flows, and MCP Apps
when there are concrete use cases. See the
[original capability plan](../.archive/agent-capability-plan.md) and
[optional MCP plan](../.archive/skills-and-mcp-plan.md#phase-2-implemented-deferred-tools-and-optional-mcp).

## Agent definition and tool follow-ups

- Explore model-directed dependent tool calls in one response. The model would
  explicitly bind an earlier result to a later call. The existing
  [programmatic bridge](../public/code/03-reference/03-tools/03-command-sandboxing.md)
  already lets Python code compose registered tools.
- Decide whether callbacks need a per-instance state factory. Copying a recipe
  preserves its callback functions and their captured state.
- Explore inter-agent steering that can revise work in progress, beyond
  ordinary message delivery and cancellation.
- Review model-facing lifecycle and termination controls as requirements become
  clearer.
- Explore dynamic Go plugins and external-process extensions where the tool
  worker and host-registered tools cannot meet the integration requirements.
- Revisit named tool binding, typed tool authoring, definition tags, and YAML
  convenience features such as templating when concrete use cases arise.

The [original backlog](../.archive/agent-definition-plan/future-work.md) and
[phased definition plan](../.archive/tools-subagents-todo.md) preserve the
earlier proposals.

## Messaging follow-ups

- **Declarative channel membership.** Let Go or Code YAML team definitions
  declare which channels to provision and which roles subscribe. Apply ordinary
  broker ownership, authorization, and quotas. Verify that failed preparation
  starts no member tasks and releases unused resources.
- **On-demand recipe refresh.** Decide whether a dedicated `load_subagents` tool
  is useful alongside full configuration reload and the proposed
  [`load_agent` capability](#deferred-subagent-activation).
  Validate refreshed recipes atomically and apply them to future instances.
- **Direct sends to multiple agents.** Define how a single send addresses a list
  of IDs and how admission handles stale recipients, authorization, and capacity.
  The current direct-send API accepts one ID.
- **Remote broker lifecycle.** Revisit automatic recovery of external broker
  registrations across client restarts and live backend migration as separate
  proposals. See the [isolation and interoperability backlog](deployments-and-isolation.md#isolation-and-interoperability-follow-ups)
  for A2A.

The [original messaging plan](../.archive/agent-messaging-plan.md#phase-6-declarative-teams)
has the deferred design details. Code already starts declared team members and
supports saved conversation restore. The open work here is about messaging setup
and recovery.
