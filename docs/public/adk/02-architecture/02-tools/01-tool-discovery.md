---
slug: sdk/architecture/tool-discovery
---

# Tool discovery

To an agent, declaration and definition of a tool consists of four parts:

1. Name of the tool
2. Short description
3. Long description
4. Schema of input and output argument

Tool discovery is all about which one of these to provide to the agent, and when.

## Exposure

- **Direct tool** loads 1~4 upfront at session start. This suits frequently used tools such as `read` in a coding agent.
- **Deferred tool** become callable once their schemas are loaded.
- **Suggested tool** contributes its name and a short description to the startup prompt.
- **Hidden tool** initially shows nothing to the agent and only appears to the model when searched.

## Search and Load Tools

### Modes

There are several ways tools can be searched and loaded.

- **Client mode** uses harness tools to search and load. The harness adds the selected definitions to later API requests.
- **Server mode** gives the provider a catalog upfront. The provider searches it and loads the matches for the model.
- **Hybrid mode** uses the provider's search and loading protocol, with the harness performing the lookup.

ZenLoop defaults to server mode on eligible direct models and uses client mode when hosted search is unavailable. The table shows ZenLoop support and calls out additional modes available through provider APIs.

### Namespaces

A namespace groups related tools under one name and description. When a tool it put in a namespace, it is not shown to the agent even if the tool within it is set to direct mode. Only when ZenLoop's search tool explicitly searches or loads the tool will the agent see its name and details. This is somewhat analogous to browsing a filesystem; you don't know whats in a folder until you open it.

On a related note, MCP tools are in some sense automatically grouped into namespaces by default, more specifically by their _MCP server_.

### ZenLoop Tool Load

For tools marked as deferred, ZenLoop provides a `search_tools` tool to find matches by name or description. The result contains metadata such as the name, short description, and whether the tool is already loaded. `load_tools` acknowledges the names, and after the current turn finishes, ZenLoop includes the full schema in the next model request. The model can also start at `load_tools` when it already knows the name.

### Provider Overview

| Provider                                                                                             | Server mode                                                                                                      | Hybrid mode                                                                                                                    | Client mode                                                                                                                                                                         | Namespaces                                                                                                              |
| ---------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------ | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------- |
| [OpenAI Responses](https://developers.openai.com/api/docs/guides/tools-tool-search)                  | **Recommended.** Hosted tool search on eligible direct models.                                                   | **Not supported in ZenLoop.** The API supports client-executed `tool_search`.                                                  | **Supported.** Eligible models can load definitions mid-session with `additional_tools`.                                                                                            | **Native.** With hosted search, the model initially sees the namespace name and description for grouped deferred tools. |
| [Anthropic Messages](https://platform.claude.com/docs/en/agents-and-tools/tool-use/tool-search-tool) | **Recommended.** Anthropic searches deferred definitions on eligible direct models.                              | **Not supported in ZenLoop.** The API resolves `tool_reference` blocks returned by your search tool.                           | **Supported.** Eligible models can load definitions mid-conversation via [`tool_addition`](https://platform.claude.com/docs/en/build-with-claude/mid-conversation-system-messages). | Group metadata is included in individual tool descriptions for hosted search.                                           |
| [Gemini Interactions](https://aistudio.google.com/docs/tool-retrieval)                               | **Recommended.** Gemini searches deferred definitions on eligible direct models.                                 | **Supported.** When configured, ZenLoop uses Gemini's client-side retrieval and returns full definitions in `function_result`. | **Supported.** ZenLoop search and loading work without native retrieval.                                                                                                            | Group metadata is included in individual tool descriptions for hosted search.                                           |
| [OpenRouter](https://openrouter.ai/tool/tool-search/)                                                | **Not supported in ZenLoop.** OpenRouter offers hosted search on its Responses and Anthropic Messages endpoints. | **Not supported.**                                                                                                             | **Recommended.** ZenLoop uses Chat Completions and includes callable definitions in `tools` on each request.                                                                        | ZenLoop search groups and filters tools by namespace.                                                                   |

## Permissions

Each agent has its own set of loaded tools. The agent's capability policy controls which tools it can discover, load, and invoke. This lets two agents share a catalog while giving each access to the tools it needs.

MCP connection and discovery are independent settings. [MCP tools](02-mcp-tools.md)
