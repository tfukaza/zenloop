> Historical proposal. The shared `search_tools` / `load_tools` contract in
> [the consolidated plan](skills-and-mcp-plan.md#portable-deferred-tool-contract) supersedes discovery and loading below.

# Headless MCP support and runtime capability loading

Status: proposed design, saved 2026-11-15. Not implemented. Recheck current APIs before implementation.

## Principles

Use the official [Go MCP SDK](https://github.com/modelcontextprotocol/go-sdk) for optional support for tools, resources, prompts, and image results.

Keep responsibilities separate:

- ZenLoop SDK supplies explicit connections, capability adapters, execution, and provider-neutral results.
- ZenLoop Code owns discovery, startup selection, runtime loading, search, and code invocation.

**Being available in a catalog, being loaded into an agent, and being invoked are distinct states.** This principle applies to tools, skills, and MCP capabilities. Search does not activate capabilities. Keep startup selections distinguishable from runtime additions.

MCP does not currently standardize tool deferral. Neither the released 2026-07-28 schema nor the inspected draft defines a deferred-loading field. Preserve metadata, but do not interpret vendor-specific hints such as `anthropic/alwaysLoad` as loading instructions. Loading policy belongs to ZenLoop Code. See the [MCP schema](https://github.com/modelcontextprotocol/modelcontextprotocol/blob/main/schema/2026-07-28/schema.ts).

## SDK interfaces and results

Add an optional `sdk/mcp` adapter package. Core SDK packages must not import the MCP dependency.

- Provide ZenLoop-owned `ServerConfig` and `Client` types with explicit connection and cleanup.
- Support stdio commands and Streamable HTTP URLs, with arguments, environment, working directory, headers, and an optional host-supplied HTTP client.
- Expose methods to obtain executable tool adapters, list resources and templates, read resources, list prompts, and retrieve prompt messages.
- Return ordinary `tool.Tool` implementations. SDK applications explicitly choose what to register and expose; the SDK imposes no discovery or loading strategy.
- Preserve remote identities and schemas. Generate deterministic, collision-safe ZenLoop names using the configured server name.
- Validate arguments before remote execution and structured output against its remote schema. The adapter's result schema describes its complete result envelope.

Introduce generic `tool.Result` with object `Data` and optional ordered model-facing `Content`, supporting text and images. Update the low-level execution contract and consumers together; typed tool implementations can continue returning ordinary objects through adapters.

- Without explicit content, preserve existing JSON-envelope rendering.
- With explicit content, present text and images natively without duplicating image base64 in model-visible text.
- Preserve data, content, errors, and call identities through callbacks, background work, history, transcripts, and execution bridges.
- Extend OpenAI, Anthropic, and Google adapters for native image results. Providers unable to represent images return an explicit unsupported-content error.
- Preserve unsupported MCP content as structured result data with an explicit model-visible indication.

## ZenLoop Code discovery and configuration

Read definitions from optional `mcp.servers` in `.zenloop/config.yaml`, with equivalent typed Go configuration:

```yaml
mcp:
  servers:
    notes:
      command: python
      args: ["/path/to/notes_server.py"]
    docs:
      url: https://example.com/mcp

root:
  tools: [read, search_tools, describe_tool, load_tools]
```

Connect configured servers and fetch their catalogs at startup. Catalog acquisition does not put remote tool schemas in the model prompt.

Use one Code-owned catalog for available native and MCP tools:

- `search_tools(query, cursor?)` returns matching names, descriptions, sources, and loading state. Return all matches through deterministic pagination rather than silently selecting a top subset.
- `describe_tool(name)` returns argument/result schemas and execution guidance without activation.
- `load_tools(names)` adds selected tools to the invoking agent's native tool list at the next safe tool-batch boundary.
- Existing startup `tools` selections determine initial native exposure. Track them separately from runtime additions.
- Runtime additions last for the agent's lifetime, including follow-up tasks; they do not modify recipes, files, siblings, or existing children.
- Apply the same capability restrictions to search, description, native loading, and code invocation.

Support code invocation through the existing explicitly configured execution backend:

- Scripts can describe and call catalog tools without adding them to the native tool list.
- Do not inject the entire catalog's schemas into the model prompt or `execute_code` description.
- Provide explicit image emission so scripts choose which returned images reach the model.
- Retain execution and transport limits; oversized results return explicit errors.
- Without a configured code backend, expose search and native loading only.

Expose resource listing, template listing, resource reads, prompt listing, and prompt retrieval as ordinary catalog capabilities. Retrieved prompts are messages returned as data, not automatic system-prompt replacements. Resource URIs remain scoped to their server and are not mounted into `docs://` or `skills://`.

## Headless lifecycle and optionality

- Go applications opt in through imports. CLI support requires `zenloop_mcp`; include it in the existing full-feature build configuration.
- Builds excluding MCP must not link its dependency chain. No configured servers means no MCP connections, processes, or background workers.
- Hosts own clients and close them after dependent sessions finish. The Code CLI manages this ownership automatically.
- Share connections among agents using the same client; keep loading state agent-specific.
- Fail startup before inference if any configured server cannot connect or its required catalog fetch fails. Clean up partial initialization.
- Use configured headers or host-provided authentication. Do not add browser login, credential prompts, approval dialogs, or interactive elicitation.
- Do not advertise unsupported interactive capabilities. Unexpected input requests fail clearly without waiting for a person.
- Honor cancellation and execution deadlines. Do not automatically replay failed tool calls whose effects may already have occurred.
- Defer live catalog refresh, MCP configuration reload, legacy SSE, hosted provider MCP, and MCP Apps UI support.

## Implementation documentation and validation

During implementation, add the catalog/startup/runtime distinction to architecture documentation and align the bundled-resource plan with it. The principle is shared across tools, skills, and MCP; this feature implements tool discovery and MCP support rather than an unrelated redesign of every capability.

Follow repository test-design and independent-review requirements. Cover:

- Stdio and local HTTP discovery, calls, resources, and prompts.
- Startup failure, partial cleanup, cancellation, concurrent calls, and process termination.
- Search without activation, code invocation without native activation, and agent-local loading across follow-up tasks.
- Identical capability restrictions across access paths.
- Invalid schemas/arguments/results, naming collisions, remote errors, and unsupported interactive requests.
- Images through native calls, explicit code emission, retained history, and provider serialization.
- Dependency exclusion and CLI build-tag combinations.

Use deterministic fake models and local MCP fixtures. Measure binary-size difference, idle memory, catalog growth, large responses, and subprocess memory separately. Do not promise an unmeasured memory budget.
