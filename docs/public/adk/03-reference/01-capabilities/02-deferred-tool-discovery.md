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

## Select a discovery mode

| `model.discovery` | Go value | Who searches and loads |
| --- | --- | --- |
| `provider` | `model.ToolDiscoveryProvider` | The provider searches its catalog and loads matches. |
| `client` | `model.ToolDiscoveryClient` | The developer’s tool searches. ZenLoop’s `load_tools` loads the names selected by the model. |
| `hybrid` | `model.ToolDiscoveryHybrid` | The developer’s tool searches. The provider loads the returned matches. |

With the setting omitted, eligible direct OpenAI, Anthropic, and Google
bindings use hosted retrieval. Other bindings use client discovery when the
agent registers `tool_search`. Configuration fails if there are enabled
deferred tools and neither discovery path is available. Server mode rejects a
`tool_search` registration, including when server mode was selected by default.
Explicit client and hybrid require an enabled, direct, foreground `tool_search`.
Unsupported modes fail during configuration. See the
[provider matrix](../../02-architecture/02-tools/01-tool-discovery.md#provider-overview).

In client mode, `model.options.native_tool_loading: true` allows eligible
OpenAI and Anthropic models to receive inline definition updates.

## Register `tool_search`

Register the tool with `Agent.Tools`, or provide it in Code's Go host bindings
and select it in YAML. The host owns the description, argument schema, and
lookup implementation. A lookup can query an internal catalog or a proxy.
ZenLoop owns the result schema. Return an object with a required `tools` array
of up to 20 distinct canonical names, ordered from most to least relevant.
Use `{"tools":[]}` when there are no matches. Go implementations can marshal
`tool.SearchResult`. The names must resolve to enabled deferred tools for the
agent. ZenLoop rejects unknown, disabled, and direct names. Provider rules for
schema declaration apply when the adapter sends the matches.

| Hybrid provider | Result sent to the provider |
| --- | --- |
| OpenAI Responses | Full definitions in `tool_search_output`. |
| Anthropic Messages | `tool_reference` blocks. Matching definitions are declared in the top-level `tools`. |
| Google Interactions | Full function definitions in `function_result.result`. |
| OpenRouter Responses | Full definitions in a client `tool_search_output` item on eligible routes. Availability depends on the account and route. |

## Namespaces

Set `Agent.ToolNamespaces` in Go or `tool_namespaces` in Code. Each entry names a group, describes its purpose, and lists canonical tool names already assigned to the agent. A tool can belong to one namespace. MCP tools automatically group by their attached server.

A developer’s search may accept a namespace argument or use group descriptions for ranking. The result always contains individual canonical tool names.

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

Google carries relevant discovered schemas through compaction. A change to an
already exposed schema can restart the native prefix at a completed exchange
boundary. ZenLoop preserves the signed records in retained history and
declares the current callable schema in the new request. That restart can
reduce cache reuse. The request presents earlier exchanges as readable text,
in which a tool result carries one omission notice per image. When images are
enabled, those images follow the result's text as user input. An undiscovered
tool remains available through its configured search when its catalog entry
changes.

## Client discovery

The model can pass names returned by `tool_search` to `load_tools`, or pass
names it already knows. ZenLoop validates the entire list before loading.
Duplicates and already-loaded names are safe. Tools become callable on the
next model request after the current tool batch ends.

```json
{"names":["lookup_product","estimate_shipping"]}
```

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
    discovery: hybrid
  tools: [read, tool_search]
  deferred_tools:
    - name: lookup_product
      mode: suggested
    - name: estimate_shipping
      mode: suggested
    - name: internal_catalog
      mode: hidden
```

The host supplies `tool_search` and the example catalog tools. For example, a
Go host can register a tool that searches its directory by the supplied query.

```go
type directorySearch struct {
    find func(context.Context, string) ([]string, error)
}

func (s directorySearch) Definition() tool.Definition {
    return tool.Definition{
        Name: model.ToolSearchName,
        Description: "Find product and shipping tools by capability.",
        Parameters: map[string]any{
            "type": "object",
            "properties": map[string]any{"query": map[string]any{"type": "string"}},
            "required": []string{"query"},
            "additionalProperties": false,
        },
    }
}

func (s directorySearch) Execute(ctx tool.Context, raw json.RawMessage) (tool.Result, error) {
    var args struct { Query string `json:"query"` }
    if err := tool.DecodeArguments(raw, &args); err != nil {
        return tool.Result{}, err
    }
    names, err := s.find(ctx.Context, args.Query)
    if err != nil {
        return tool.Result{}, err
    }
    data, err := json.Marshal(tool.SearchResult{Tools: append([]string{}, names...)})
    return tool.Result{Data: data}, err
}
```

Pass the tool through `code.Bindings.Tools` when loading the YAML with Code.
In the Go SDK, register it directly in `Agent.Tools`. MCP adapters supply
additional deferred tools through their configured connections. [MCP configuration](../../../code/03-reference/03-tools/02-mcp-configuration.md)
