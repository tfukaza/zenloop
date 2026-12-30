---
slug: sdk/architecture/agents
---

# Agents

The heart of ZenLoop, or any harness for that matter, are the agents. Agents take instructions and run LLMs in a loop to execute its task, calling tools along the way.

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
