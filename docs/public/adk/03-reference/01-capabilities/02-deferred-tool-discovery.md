---
slug: sdk/reference/deferred-tools
api: sdk/tool
---

# Deferred tool discovery

Register tools according to when the model should see their names and schemas. Tool registration, retrieval, and permission to execute are independent.

## Discovery APIs

| API or setting | Behavior |
| --- | --- |
| `Agent.Tools` / `tools` | Send names and schemas in the leading tool declarations. |
| `Agent.DeferredTools` / `deferred_tools` | Register tools whose schemas become callable on demand. |
| `sdk.DeferredTool.Mode` / `mode` | Choose `suggested` or `hidden` when ZenLoop manages discovery. Omit the mode to use `hidden`. |

Register each name once. Capability policies apply to discovery and invocation. When ZenLoop manages discovery, an unloaded suggested tool contributes its exact name and a short description to the startup prompt. ZenLoop uses the first line of the tool description, trims it, and limits it to 180 bytes at a UTF-8 boundary. Hidden tools surface through explicit discovery. A known name can be loaded directly on the portable path.

In Go, assign a slice of `sdk.DeferredTool` values to `Agent.DeferredTools`. Each value pairs a `Tool` with a `Mode` such as `sdk.DeferredToolSuggested` or `sdk.DeferredToolHidden`.

## Provider retrieval

OpenAI Responses, Anthropic Messages, and Gemini Interactions can search declared deferred tools on selected direct models. The API can retrieve a schema and ask ZenLoop to execute the tool in the same response. ZenLoop retains the provider's search records at their original positions so later stateless requests can replay them. Managed gateways and unsupported model selections use the portable path.

The default selects provider search on supported direct OpenAI, Anthropic, and Gemini models. Other bindings use ZenLoop search. Set `model.discovery: provider` (Go `model.ToolDiscoveryProvider`) to require hosted search, or `model.discovery: zenloop` (Go `model.ToolDiscoveryZenLoop`) to require ZenLoop search. An explicit unsupported provider selection fails at binding.

With ZenLoop discovery, `model.options.native_tool_loading: true` enables supported OpenAI or Anthropic inline updates or Gemini client retrieval.

Gemini's native client search returns a bounded set of schemas. Narrow a broad
search or use the exact canonical name to find a later match. Metadata paging is
available through portable `search_tools`.

When hosted search is active, the provider controls startup visibility and both ZenLoop modes use its catalog.

| Hosted retrieval | Initial model context |
| --- | --- |
| OpenAI Responses | Standalone functions expose names and descriptions. Namespaces and MCP servers expose a group summary. [OpenAI tool search](https://developers.openai.com/api/docs/guides/tools-tool-search#use-namespaces-where-possible) |
| Anthropic Messages | Individual deferred definitions enter the model context when retrieved. [Anthropic tool search](https://platform.claude.com/docs/en/agents-and-tools/tool-use/tool-search-tool) |
| Gemini Interactions | Deferred functions expose names and short descriptions. [Gemini tool retrieval](https://aistudio.google.com/docs/tool-retrieval#server-side) |

With Gemini client search and OpenAI inline loading without hosted search, ZenLoop manages discovery and applies the configured modes.

## Namespaces

Set `Agent.ToolNamespaces` in Go or `tool_namespaces` in Code. Each entry names a group, describes its purpose, and lists canonical tool names already assigned to the agent. A tool can belong to one namespace. MCP tools automatically group by their attached server.

ZenLoop search matches namespace names and descriptions. Pass the optional `namespace` argument to limit results to a group. Search still returns individual tools, and loading uses their canonical names.

```yaml
deferred_tools:
  - name: lookup_customer
  - name: list_orders
tool_namespaces:
  - name: crm
    description: Find customer records and orders.
    tools: [lookup_customer, list_orders]
```

## Updating an agent's tools

Call `Session.Update` with an `AgentUpdate` to replace either of the two
assignment lists. Omit a tool from a supplied list to remove its registration,
or replace the implementation under the same name to update it. Supply both
lists in one update to move a tool between them. Change a deferred entry’s mode in the deferred list. Set
`Capabilities.Tools[name] = false` to disable a registered tool. Surviving
names keep their selections unless the update specifies a new one. Changes
take effect at a safe turn boundary, and already-started invocations finish
with their original implementation.

OpenAI Responses appends new and replacement eager schemas as typed
`additional_tools` items. The current allowlist retires removed inline
definitions. Replacing a schema under the same name can trigger a cache miss
even when earlier items stay in place. Anthropic translates changes into
native tool addition and removal blocks.

Gemini carries relevant discovered schemas through compaction. A change to an
already exposed schema can restart the native prefix at a completed exchange
boundary. ZenLoop preserves the signed records in retained history and
declares the current callable schema in the new request. That restart can
reduce cache reuse. The request presents earlier exchanges as readable text,
in which a tool result carries one omission notice per image. When images are
enabled, those images follow the result's text as user input. An undiscovered
tool remains available through its configured search when its catalog entry
changes.

## Portable discovery

ZenLoop supplies `search_tools` and `load_tools` when applicable, subject to selection and policy. Reserve both names for SDK use. The portable path lets the model search by description or request a known name directly. Loading takes effect on the next model request, after the current tool batch ends. A retained load requires the same enabled tool registration in the baseline configuration.

```mermaid
flowchart LR
accDescr: The agent can search for a tool name or use one it already knows. Loading adds the tool schema to the next model request.
    Search[Search by name or description] --> Load[Load the exact name]
    Known[Use a known name] --> Load
    Load --> Request[Tool schema on the next request]
```

Search returns names, descriptions, source and loading state through bounded
pagination. Empty filters list entries; names and descriptions support literal
case-insensitive substring searches. Even exact-name search never loads anything.
Current host registrations use `host` provenance; server identity must come from
explicit adapter metadata rather than guessing from names.

Call `load_tools({"names":["lookup_product","estimate_shipping"]})` to request
native exposure. The complete list is validated first; unknown or forbidden names
reject it without partial loading. Duplicates and already loaded names are safe.
The acknowledgement contains names and next-request availability, not schemas.
Native calls can use the tools only after the current tool batch completes.
Batch related loads together to avoid unnecessary tool-list changes.

Portable search and load results contain metadata only. Loading exposes the schema
for a later native call and does not execute the tool. In Gemini client mode, the
native search result itself carries the schemas.

Loaded names belong to the invoking agent and persist across follow-up tasks.
Children and siblings have independent state. Updates preserve still-permitted
loaded names; removing or disabling a name clears its state, so enabling it later
requires loading again. Capability selection controls permission, not exposure.
Code invocation remains independently authorized and need not load native schemas.
All calls retain ordinary validation, hooks, scheduling and cancellation.

Code resolves both configuration lists through the same registry and execution policies.

```yaml
defaults:
  model:
    client: google
    id: gemini-4-neon
    discovery: zenloop
    options:
      native_tool_loading: true
  tools: [read, write, edit, bash, search, glob]
  deferred_tools:
    - name: lookup_product
      mode: suggested
    - name: estimate_shipping
      mode: suggested
    - name: internal_catalog
      mode: hidden
```

The host supplies the example catalog tools. MCP adapters register discovered tools in
the same catalog. Configure their connections separately. [MCP configuration](../../../code/03-reference/03-tools/02-mcp-configuration.md)
