---
slug: harness/architecture/agents
---

# Project agents

ZenLoop Code resolves an ADK agent definition for a project directory. The definition selects the model, instructions, and capabilities for the root agent. A project can also declare named child agents, each with its own settings and conversation once it starts work.

## Configuration layers

Session settings establish shared resources, such as messaging and work limits. Project defaults supply starting values for each agent. Settings for the selected agent then override those defaults. A child resolves its settings from the defaults and its own declaration.

```mermaid
flowchart TD
accDescr: Code combines project defaults with the selected agent's settings to produce the definition it runs.
    Defaults[Project defaults] --> Resolved[Resolved agent]
    Agent[Agent settings] --> Resolved
```

## Project instructions

A project agent receives the project working directory alongside its system instructions.

A project can define standing instructions for the root agent in its configuration. A Markdown child definition can supply its prompt in the body and use frontmatter for metadata and settings. For example, a project might give its main agent instructions for making changes and give a reviewer child instructions for reporting findings. When configuration reload is enabled, valid changes apply to the requesting agent at a turn boundary. Other running agents keep their resolved settings.

## Coding tools and skills

Code supplies tools for reading, searching, and editing files and running commands. A skill can teach the agent how to use those tools for a project task such as reviewing migrations. The agent's capability selection determines which operations and skills it can use. Session policy sets a ceiling that each agent can narrow. Workspace permissions and execution isolation govern the resources a tool can reach.

## MCP tools

Model Context Protocol (MCP) servers can add tools to Code's catalog. Their tool schemas are deferred by default. The agent can search for a tool by description, load its schema, and call it in a later tool batch. The same capability policy applies to built-in and MCP tools.

[Project configuration reference](../03-reference/02-project/01-project-configuration.md)
