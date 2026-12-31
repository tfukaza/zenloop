# OpenRouter Responses and hybrid tool discovery

OpenRouter now uses Responses. Developer-defined client discovery and all four
hybrid adapters are implemented and covered by local HTTP fixtures. Live
OpenRouter route and account qualification remains pending. The adapter keeps
hybrid as an explicit preview selection. See [live OpenRouter follow-up](#live-openrouter-follow-up).

Both phases follow the [greenfield cutover rule](../../AGENTS.md).

## Phase 1 — Cut over OpenRouter to Responses

1. Replace `/chat/completions` with `/responses` in the
   [OpenRouter adapter](../../sdk/provider/openrouter/openrouter.go). Convert
   ZenLoop messages, tool definitions, and tool results to the stateless
   Responses request. Decode typed output, stop reasons, errors, and usage
   into the SDK model types. Replay native items in order and correlate tool
   results with their original provider call IDs. Remove OpenRouter’s use of
   the shared Chat Completions codec, which also serves Inception.
   [OpenRouter Responses reference](https://openrouter.ai/docs/api/api-reference/responses/create-a-response)
2. Update the typed settings and the
   [Code provider binding](../../code/provider/openrouter.go). Map routing,
   structured outputs, tool choice, and reasoning settings to the Responses
   request. Use the existing replay check to distinguish `/responses` from
   Chat Completions even when the provider, model, and base URL match. Keep
   the public provider ID `openrouter`. Update the
   [provider conformance fixtures](../../sdk/provider/internal/conformance/)
   for content, replay, and gateway paths along with the adapter and Code YAML
   tests.
3. Qualify ordinary generation and a multi-turn tool exchange on representative
   OpenRouter routes. Run a separate live probe for the complete client-search
   exchange. Verify the search declaration, emitted call type and ID, schema
   loading with `tool_search_output`, and continuation after SDK compaction.
   The adapter follows the documented OpenRouter Responses path with a loaded
   `tool_search` function, its normal result, and a client
   `tool_search_output` carrying the matched schemas. The paid probe pins one
   upstream route. An OpenRouter API credential and a model/route pair are
   required to run it. Verify account admission separately. An upstream route
   can return a successful exchange even when OpenRouter sends deferred
   definitions up front.
   [OpenRouter client-side search](https://openrouter.ai/docs/guides/features/server-tools/tool-search#client-side-tool-search)

**Acceptance.** Generation, image input, structured output, ordinary tool
calls, and portable deferred loading work through `/responses`. A new Responses
session can resume from its own checkpoint. The old OpenRouter wire path and
fixtures are removed. The live probe is checked in. No account or route has been qualified in this workspace.
Update the Go and YAML examples and the public provider, tool discovery, and
MCP docs with the endpoint cutover.

## Phase 2 — Add hybrid support across the four providers

### Discovery configuration and search contract

| `model.discovery` | Behavior |
| --- | --- |
| `provider` | The provider searches its deferred catalog. Reject a `tool_search` registration. |
| `client` | The developer’s `tool_search` returns matches. The model uses `load_tools` to expose selected definitions. |
| `hybrid` | The developer’s `tool_search` returns matches. The adapter passes them to the provider’s loading protocol. |

With discovery unset, prefer hosted search on eligible bindings. Otherwise, use
client mode when the agent registers `tool_search`. If the agent has deferred
tools and neither path is available, return a configuration error. Apply the
same validation when the default resolves to `provider`. Explicit client and
hybrid modes require an enabled, direct `tool_search` tool that runs in the
foreground. Unsupported explicit modes fail during configuration.

Bind the mode against the agent’s effective tool selection during
[definition preparation](../../sdk/definition.go) and reuse that validation in
the [update path](../../sdk/update.go), including model-only updates and
per-request `Configure` changes. Check restored definitions against their
[session tool protocol binding](../../sdk/internal/providerbinding/tool_session.go). Pass discovery
through the named-client and Code provider bindings, including
`ModelConfig.Discovery` for OpenRouter.

Reserve `tool_search` for developer registration. The developer supplies its
description, argument schema, and implementation, which may query a local
registry or a proxy. ZenLoop validates a result object with this shape.

```json
{"tools": ["lookup_customer", "list_invoices"]}
```

`tools` is a required, bounded, ordered array of canonical names. An empty array
means no matches. Every name must resolve to an enabled deferred tool with a
schema and invocation binding in the agent’s registry. Use one SDK-owned output
schema and run `tool_search` through
[prepared tool execution](../../sdk/tool_runtime.go) so the existing registry
applies argument and result validation and tool callbacks. Resolve matches from
the definitions prepared for that model request. Adapters receive the resolved
definitions. The provider enforces its own rules about when schemas must be
declared. Preserve the provider’s error message when forwarding it.

Remove the auto-injected `search_tools` and replace the `zenloop` selector with
`client` and `hybrid`. Use `hybrid` to select Gemini’s existing native client
retrieval path. Keep native inline loading available within client mode where
supported. In Code, bind `tool_search` through the host’s tool catalog like a
regular implementation and update the discovery-tool special cases in
[configuration](../../code/config.go), [tool selection](../../code/tools.go),
and the [tool container protocol](../../code/toolcontainer/internal/protocol/stream.go).
Update recipes and fixtures that relied on the injected implementation.

### Adapter work

| Provider | Hybrid wire protocol |
| --- | --- |
| Gemini Interactions | Adapt the existing client retrieval path to the registered tool. Return full function definitions in `function_result.result`. [Gemini tool retrieval](https://aistudio.google.com/docs/tool-retrieval#client-side) |
| OpenAI Responses | Declare client-executed `tool_search`, dispatch `tool_search_call` to the registered tool, and return full definitions in `tool_search_output` under the original call ID. [OpenAI tool search](https://developers.openai.com/api/docs/guides/tools-tool-search#client-executed-tool-search) |
| Anthropic Messages | Declare `tool_search` as a direct function. Include eligible deferred definitions in `tools` and return `tool_reference` blocks in the search tool’s result. [Anthropic custom tool search](https://platform.claude.com/docs/en/agents-and-tools/tool-use/tool-search-tool#custom-tool-search-implementation) |
| OpenRouter Responses | Use the Responses client-side preview exchange. Return full definitions in `tool_search_output` on qualified routes. [OpenRouter client-side search](https://openrouter.ai/docs/guides/features/server-tools/tool-search#client-side-tool-search) |

Extend the existing [tool replay timeline](../../sdk/internal/toolreplay/replay.go)
and [compaction exposure handling](../../sdk/compaction/tool_exposures.go).
Preserve valid tool exposures and call correlation across replay, checkpoint
restore, and compaction. When a tool is revoked or replaced, invalidate its old
exposure and recheck capability at invocation.

**Acceptance.** For each provider, run a custom search through a fixture
registry, invoke a match on the next request, compact and restore from a
checkpoint, then revoke the tool and verify that it can no longer be discovered
or invoked. Cover creation and update validation, empty results, invalid
matches, and provider error propagation. Use Inception to cover portable
client discovery and rejection of explicit `hybrid` on an unsupported
binding. Update the Go and YAML examples, the public provider table, and the
deferred-discovery reference in the same change.

## Verification

The SDK, Code, and experiment tests cover the cutover and local hybrid
exchanges. The cross-provider fixture tests search, invocation, checkpoint
restore, compacted exposures, and revocation.

### Live OpenRouter follow-up

- [ ] Run the live Responses smoke test for ordinary generation and a multi-turn tool exchange.
- [ ] Run the hybrid probe below for each target route. Confirm the account is enrolled in client-side deferral, verify that deferred schemas are withheld and then loaded through `tool_search_output`, and check continuation after compaction.
- [ ] Record the tested model IDs, upstream routes, and results here before promoting hybrid discovery beyond preview.

```sh
ZENLOOP_LIVE_TESTS=1 \
ZENLOOP_OPENROUTER_MODEL='model-id' \
ZENLOOP_OPENROUTER_ROUTE='upstream-route' \
go test ./code/internal/integration -run TestLiveOpenRouterHybridSearch -v
```

Supply `OPENROUTER_API_KEY` through the environment before running the probe.
