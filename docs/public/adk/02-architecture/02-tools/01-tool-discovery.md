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

- **Server mode** (`provider`) sends the provider a catalog of deferred tools. The provider searches the catalog and loads matching definitions.
- **Client mode** (`client`) uses a developer-registered `tool_search` to find names. The model calls ZenLoop’s `load_tools` to load selected definitions.
- **Hybrid mode** (`hybrid`) uses the same developer-registered search. ZenLoop returns the matches through the provider’s loading protocol.

ZenLoop defaults to server mode on eligible direct models. On other bindings, it uses client mode when the agent registers `tool_search`. An agent with enabled deferred tools needs one of these discovery paths. Explicit client and hybrid modes require an enabled, direct, foreground `tool_search`. Server mode rejects that registration.

### Namespaces

A namespace groups related tools under a name and description. Direct tools remain callable. Deferred tools follow the selected provider’s disclosure rules. MCP tools are grouped by server. Developers can use groups in their own search implementation.

### Search results

`tool_search` returns an ordered array of canonical deferred-tool names, for example `{"tools":["lookup_customer"]}`. The search can query local or remote catalogs. ZenLoop validates the matches against the agent’s tool registry. In client mode, `load_tools` exposes the selected schemas on the next model request, after the current tool batch. The model can start with `load_tools` when it already knows the names. In hybrid mode, the provider receives the matched definitions or references as part of the search result.

### Provider overview

| Provider | Server mode | Hybrid mode | Client mode | Namespaces |
| --- | --- | --- | --- | --- |
| [OpenAI Responses](https://developers.openai.com/api/docs/guides/tools-tool-search) | **Recommended** on eligible direct models. | **Supported** on eligible direct models through client-executed tool search. | **Supported.** Eligible models can use inline `additional_tools`. | Native groups with hosted search. |
| [Anthropic Messages](https://platform.claude.com/docs/en/agents-and-tools/tool-use/tool-search-tool) | **Recommended** on eligible direct models. | **Supported** on eligible direct models through `tool_reference` results. | **Supported.** Eligible models can use inline `tool_addition`. | Hosted search receives group metadata in deferred descriptions. |
| [Google Interactions](https://aistudio.google.com/docs/tool-retrieval) | **Recommended** on eligible direct models. | **Supported** on eligible direct models through client-side retrieval. | **Supported.** | Hosted search receives group metadata in deferred descriptions. |
| [OpenRouter Responses](https://openrouter.ai/docs/guides/features/server-tools/tool-search#client-side-tool-search) | **Not supported** in ZenLoop. | **Preview.** Requires a route and account with client-side deferral. | **Recommended.** Uses ordinary Responses function calls. | Developer-managed grouping in client and hybrid modes. |
| Inception Mercury | **Not supported.** | **Not supported.** | **Recommended.** | Developer-managed grouping in client mode. |

See the [deferred discovery reference](../../03-reference/01-capabilities/02-deferred-tool-discovery.md) for the search contract and configuration examples.

## Permissions

Each agent has its own set of loaded tools. The agent's capability policy controls which tools it can discover, load, and invoke. This lets two agents share a catalog while giving each access to the tools it needs.

MCP connection and discovery are independent settings. [MCP tools](02-mcp-tools.md)
