---
slug: sdk/architecture/agents
---

# Agents

An `sdk.Agent` defines an agent's model, instructions, tools, and available subagents. An `sdk.Session` is one instance of that definition with its own ID and conversation. `NewSession` creates the root of a runtime. Every child is a session with the same API, and the tree shares resources such as the workspace and messaging backend.

## Parents and children

Declare the recipes a parent can use in `Agent.Subagents`. A recipe can produce multiple child sessions, each with its own ID and history. A child can also have children of its own. Closing or deleting a child affects its subtree. Closing the root shuts down the entire runtime.

The model can call `spawn_agent` to start a child while the parent keeps working. If the parent needs the child to finish before its next step, it can call `wait_agent` with the child ID. Go callers can prepare children with `PrepareChildren` and call `Start` on each session they want to run. When a workflow needs the children to finish before their lead starts, the workflow chooses that order explicitly.

A child's final model answer enters its direct parent's conversation. The child can stay available for follow-up, close while retaining its own history, or delete its subtree after the parent records the answer.

## Agent status

A new session is `unassigned`. Its first accepted run opens the session. An open session reports `running` during a run and `idle` when the run ends. `Stop` cancels current work and leaves the session `stopped` until an explicit `Start`. A fatal error leaves it `failed`. `Close` and `Delete` end the lifetime of the target subtree.

See [agent teams](../../03-reference/04-agent-teams.md) for delegation and [session lifecycle](../../03-reference/03-runtime/02-session-lifecycle.md) for the state transitions and shutdown behavior.

## Provider and Models

Every agent must have a __provider__ configured for the LLM API. The provider's client handles the connection to the API and manages credentials. ZenLoop provides several built-in provider clients, such as OpenAI Anthropic, and Typesafe AI. For each provider you can select one of their __models__ to use for the agent, like `gpt-6.2-astra` or `fable-5.2`. Providers and models can either be set upfront for an agent, or changed at runtime.

## System prompts

The __system prompt__ (or __instruction__ as some other SDKs call it) sets the agent's role and instructions. They can be fixed and supplied upfront, or be defined via a callback for dynamic generation. The ADK further combines the system prompt with runtime metadata such as deferred tool names or a skills list.

## Tool execution

__Tools__ are essentially predefined functions and scripts that the agent can run.

The ADK can expose an assigned tool to the model in two ways.

- **Direct** tools are available from the first model call, and the provider receives their definitions through its tool API.
- **Deferred** tools become callable on demand. When ZenLoop handles discovery, suggested tools show their names and short descriptions at startup. Hidden tools surface through explicit discovery. With portable discovery, a loaded tool becomes callable on the next model request.

## MCP tools

The ADK's Model Context Protocol (MCP) adapter connects to servers and discovers their tools. You can assign those tools to each agent as direct or deferred tools, just like regular tools.

## Skills

A skill supplies instructions and supporting files for a particular kind of work. Similar to tools, skills can either be loaded upfront or read by the agent itself.

[ADK Quickstart](../../01-quickstart.md)
