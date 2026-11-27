# Deferred tool discovery

Register immediately exposed tools in `sdk.Agent.Tools` and tools to discover on
demand in `sdk.Agent.DeferredTools`. Existing `Tools` registrations keep their
behavior. Names are unique across both lists. The SDK adds `search_tools` and
`load_tools` when accessible deferred tools exist, subject to capability selection
and policy; applications must not register conflicting tools under those names.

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

Native input schemas appear only in native definitions. Search and load results
and generated system metadata do not repeat them. Necessary output guidance
remains available once for exposed tools. Loading does not execute a business tool.

Loaded names belong to the invoking agent and persist across follow-up tasks.
Children and siblings have independent state. Updates preserve still-permitted
loaded names; removing or disabling a name clears its state, so enabling it later
requires loading again. Capability selection controls permission, not exposure.
Code invocation remains independently authorized and need not load native schemas.
All calls retain ordinary validation, hooks, scheduling and cancellation.

Code configuration uses `tools` for immediate names and `deferred_tools` for
on-demand names, resolved through the same registry and execution policies.
Neither list can contain a name also present in the other. For example:

```yaml
defaults:
  tools: [read, write, edit, bash, search, glob]
  deferred_tools: [lookup_product, estimate_shipping]
```

The two example tools must be supplied by the host. No MCP connection is implied:
MCP support remains separate proposed integration. Its adapters will use this
shared catalog, with explicit startup selections remaining immediate.

Provider-native deferral is a future optimization. Ordinary prompt caching does
not guarantee hits when native tool definitions change. The discovery experiment
supports `--production-load` to compare this flow against inline search; historical
`describe_tool` evidence does not directly measure the new contract.
