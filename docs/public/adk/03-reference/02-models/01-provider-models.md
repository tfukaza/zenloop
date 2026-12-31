---
slug: sdk/models
api: sdk/model
aliases:
  - reasoning-providers
  - sdk/guides/models
---

# Provider models

model.Model is the provider-independent generation boundary. Create a provider client with NewClient, select its model with SelectModel, and pass the result to Agent.Parameters.Model. ClientConfig owns transport and authentication; ModelConfig owns generation settings. OpenAI, Anthropic, Google, Inception, and OpenRouter each expose typed options.

Providers are named for their companies. Code uses the lowercase IDs
`anthropic`, `google`, `inception`, `openai`, and `openrouter` in configuration
and build tags. A named client chooses a provider, and a model selection
specifies the client and the model ID, such as `claude-haiku-4-5`.

## Model APIs

| API or setting | Behavior |
| --- | --- |
| `NewClient(ClientConfig)` | Constructs a provider client with a connection and optional transport. |
| `ListModels(ctx)`, `ModelInfo(ctx, id)` | Discover model IDs and published token limits. Provider clients implement the optional `model.ModelCatalog` interface. |
| `SelectModel(ModelConfig)` | Selects an explicit model ID and generation options without inference. |
| `Agent.Parameters.Model` | Sets the starting model for a session. |
| `Session.Update` | Changes the model at a runtime update boundary. |
| `AgentCallbacks.Configure` | Selects a model for one turn. |

For runnable examples, see [Configure a model](01-provider-models.md).

ZenLoop owns conversation history and tool execution. OpenAI and OpenRouter use Responses with
`store=false`; Google uses Interactions with `store=false`, full step replay and
no `previous_interaction_id`; Anthropic uses Messages with full content replay. Inception
uses Chat Completions with complete native assistant-message replay.
Provider-specific options are configured in Go when constructing an adapter or
through Code's typed model configuration. Effort and level fields live beside
`Model` in adapter configs and beside `id` in harness configuration; advanced
controls remain in `Options` / `model.options`. Credential sources
are configured separately; see [credentials and CI/CD](../../../code/03-reference/02-project/03-provider-credentials.md).
Prompt caching is enabled by default; see [caching defaults and verification](../../../../../sdk/provider/README.md#prompt-caching).

## Model limits

`ModelInfo` reports token limits published by the provider. A zero field means the
provider did not report that limit. `UsableInputTokens` reserves the configured
response size for shared windows and also applies any separate input ceiling.
The published output ceiling does not change the configured generation cap.

Anthropic, Google, Inception, and OpenRouter supply limits in their model APIs.
OpenRouter reports the advertised top provider, and routes can have different
limits. OpenAI joins its available model IDs with checked-in official model-card
limits. For example, GPT-6.1 Terra has a 1,050,000-token shared window, publishes a
922,000-token maximum input, and supports up to 128,000 output tokens. TypeSafe
reports the documented default per-request context for decision models. It does
not publish a separate output cap.

Selecting a model is local. Looking up model metadata can issue authenticated
requests. The bound generation model resolves its usable input window when
requested and reuses a successful result. Automatic compaction uses that window
on direct provider routes.

## Reasoning state versus summaries

These are two independent outputs:

- Opaque reasoning state must survive tool calls and later turns. ZenLoop retains
  OpenAI output items (including `encrypted_content`), Anthropic content blocks
  (including thinking signatures and redacted thinking), and Google's Interactions
  steps (including thought signatures) in immutable `Message.Replay()`. Inception retains
  complete assistant messages, including unknown fields; its documented API
  specifies no thought-signature field.
- Readable summaries appear in `Message.Reasoning()` and `ModelEnd` events when the
  provider returns them. They never enter `Message.Text()`. Requesting summaries
  does not replace retaining opaque state, and hiding summaries does not turn
  reasoning off.

Replay uses original native JSON, preserving block order, empty fields, and fields
unknown to the adapter. Do not edit, decode or synthesize signatures. The
visible text, tool calls and reasoning summaries are inspection projections;
adapters do not reconstruct assistant history from them. History snapshots copy
these public fields and share immutable private replay payloads. Native replay is
excluded from JSON, so marshaling `History()` is not a save/resume format.

All four adapters use Go's standard `net/http` and `encoding/json`; no vendor
SDK is imported. Requests merge frozen options before building a validated,
segmented JSON body. Immutable prepared message text, canonical tool envelopes,
and native replay share their retained storage with independent HTTP readers.
The body has a known content length and can be replayed for allowed redirects.
Retained native replay remains byte-exact. Outgoing blocks replay verbatim except
when Anthropic's selected cache breakpoint receives a transport-only annotation;
that overlay preserves native fields, signatures, and JSON numeric values.
Responses are read
completely, closed, and decoded into an envelope once; narrow native blocks and
optional diagnostics are projected from that envelope. This avoids SDK union
encoding, outgoing-body rewriting, and repeated whole-response diagnostic parsing.
Optional diagnostic strings and integer counters accept strict JSON types;
malformed values stay unreported. Missing/null/zero distinctions are preserved,
and mutable public fields own their bytes independently of native replay.

HTTP failures return `*provider.APIError` (import `github.com/tfukaza/zenloop/sdk/provider`)
with `Provider`, `StatusCode`, `RequestID`, `Type`, `Code`, and `Message`. Use
`errors.As` through the harness's `ProviderError`. Vendor SDK error types are no
longer returned. Transport, body-read, and cancellation errors retain their
identities through wrapping. There are no automatic retries or continuation
requests. Reusable custom HTTP clients retain their normal Go ownership contract.
The adapter applies its redirect policy on a copy of the client: redirects must
retain the original scheme and host/port, including when a custom redirect hook
is configured. Same-origin redirects preserve the caller's hook and the default
ten-hop limit when no hook is supplied. The original client and transport are
not modified. HTTP response bodies are limited to 32 MiB; exceeding that limit returns
`provider.ErrResponseTooLarge`. The model-request timeout also bounds duration.

## SDK configuration

Each adapter exposes its own `Options` and supporting Go types; applications do
not need to import vendor SDKs. Omitted fields retain provider defaults. Pointer
fields distinguish omission from explicit zero or false. `New` snapshots all
options, nested schemas, slices, pointers, beta names and extension JSON. Later
changes to those inputs do not alter existing adapters. A custom `HTTPClient`
retains its usual Go HTTP concurrency contract.

Assign the selected adapter to `Agent.Parameters.Model` using the
canonical `sdk/agentctx.AgentParameters` type. Session construction copies that
parameter value; the model implementation remains shared and must permit
concurrent calls. Runtime model changes replace the model through `Session.Update` or the harness's complete model-selection update. Static guidance lives in
`Parameters.SystemPrompt`; an optional typed callback overrides it. Both paths
still compose one `model.Request.SystemPrompt` and use each provider's native
system input. Tool protocol DTOs live in `sdk/model` independently of executable
tools, so sharing typed parameters with callbacks introduces no import cycle.

The simple controls are provider-specific:

| Adapter config | Harness field | Native request property |
| --- | --- | --- |
| `openai.ModelConfig.ReasoningEffort` | `model.reasoning_effort` | `reasoning.effort` |
| `anthropic.ModelConfig.Effort` | `model.effort` | `output_config.effort` |
| `google.ModelConfig.ThinkingLevel` | `model.thinking_level` | `generation_config.thinking_level` |
| `inception.ModelConfig.ReasoningEffort` | `model.reasoning_effort` | `reasoning_effort` |

Empty values leave the request setting omitted. Each model and provider determines
its accepted values; ZenLoop does not translate them to a common scale or enable
Anthropic thinking automatically. These fields replace the old nested effort
fields. Summaries, thinking mode, budgets, and output formats remain independent.
An explicit top-level value conflicts with the same native leaf in `ExtraBody`,
even when the values match; unrelated raw sibling fields remain supported.

OpenAI example (imports `sdk/provider/openai`):

```go
client, err := openai.NewClient(openai.ClientConfig{Connection: provider.EnvironmentConnection()})
if err != nil {
    return err
}
m, err := client.SelectModel(openai.ModelConfig{
    Model: "gpt-6.1-sol",
    ReasoningEffort: "high",
    MaxOutputTokens: 16384,
    Options: openai.Options{
        Reasoning: &openai.ReasoningOptions{
            Summary: "auto", Context: "all_turns",
        },
        Text: &openai.TextOptions{Verbosity: "low"},
        ParallelToolCalls: new(false),
        ServiceTier: "flex",
    },
})
```

OpenAI also exposes tool choice, strict function schemas, temperature, top-p,
JSON/schema text formats, prompt-cache key/options and legacy cache retention.
`Reasoning.Context` controls which available reasoning turns the service uses;
ZenLoop retains every turn regardless. The encrypted-reasoning include setting is
kept for compatibility with older Responses implementations. Cache prewarming,
server-managed conversations and server-side compaction are not agent-loop modes.

Anthropic example (imports `sdk/provider/anthropic`):

```go
client, err := anthropic.NewClient(anthropic.ClientConfig{Connection: provider.EnvironmentConnection()})
if err != nil {
    return err
}
m, err := client.SelectModel(anthropic.ModelConfig{
    Model: modelID,
    MaxOutputTokens: 16384,
    Effort: "high",
    Options: anthropic.Options{
        Thinking: &anthropic.ThinkingOptions{
            Type: "adaptive", Display: "summarized",
        },
        CacheControl: &anthropic.CacheOptions{Type: "ephemeral", TTL: "1h"},
    },
})
```

Anthropic also exposes manual thinking budgets, tool choice and parallel-use
restrictions, strict tools, structured output, sampling, stop sequences, service
tier and `Betas`. Supported thinking modes and sampling controls vary by model.
Manual `enabled` thinking requires a budget of at least 1,024 tokens and only
permits `auto` or `none` tool choice. Its budget must be below the output cap,
except when explicitly using the interleaved-thinking beta. Configure that beta
through `Betas: []string{"interleaved-thinking-2025-05-14"}`; its effect is
model-dependent. Adaptive interleaving needs no such beta.

`Display: "omitted"` still returns signed blocks, which ZenLoop preserves even
when their text is empty. `Display: "updates"` automatically adds
`thinking-display-updates-2026-08-18`. Setting `BlockBinding` automatically adds
`thinking-binding-controls-2026-08-01`; use `PrefixMismatchBehavior: "error"` to
reject invalidated reasoning. ZenLoop never changes that choice to `drop_block`
or retries after stripping signatures. Caller-supplied beta headers are retained.

Google example (imports `sdk/provider/google`):

```go
client, err := google.NewClient(google.ClientConfig{Connection: provider.EnvironmentConnection()})
if err != nil {
    return err
}
m, err := client.SelectModel(google.ModelConfig{
    Model: modelID,
    MaxOutputTokens: 16384,
    ThinkingLevel: "high",
    Options: google.Options{
        ThinkingSummaries: "auto", // "none" hides summaries, retaining signatures
        ToolChoice: &google.ToolChoice{
            Mode: "auto", AllowedFunctions: []string{"read", "bash"},
        },
    },
})
```

Google also exposes seed, stop sequences, text/JSON-schema output and service tier.
Interactions represents reasoning with dedicated `thought` steps, unlike
`generateContent`, which attaches `thoughtSignature` to parts. Interactions can
operate entirely with client-managed context; server-managed history is optional.
The Interactions adapter deliberately does not expose `generateContent` thinking
budgets, `includeThoughts`, or explicit caching. A `cached_content` request is
rejected because explicit caching belongs to a different API.

Set `google.ModelConfig.Discovery` to choose the discovery owner.
`google.Options.NativeToolLoading` enables typed search results when ZenLoop
owns discovery. `model.ToolLoadingCapabilitiesOf(selectedModel)` reports
the protocols that the adapter enables on the selected model. See
[Deferred tool discovery](../01-capabilities/02-deferred-tool-discovery.md)
for registration, portable fallback, and provider capability selection.

Selected models may expose `model.ToolHooks` for tool session validation
and request projection. The SDK owns the assigned tools and their history.
The hooks validate the adapter's session protocol and turn those facts into
an immutable request for counting and generation.

Inception example (imports `sdk/provider/inception`):

```go
client, err := inception.NewClient(inception.ClientConfig{Connection: provider.EnvironmentConnection()})
if err != nil {
    return err
}
m, err := client.SelectModel(inception.ModelConfig{
    Model: modelID,
    MaxOutputTokens: 4096,
    ReasoningEffort: "low",
    Options: inception.Options{
        ReasoningSummary: new(true),
        ReasoningSummaryWait: new(true),
    },
})
```

Inception also exposes temperature, stop sequences, tool choice, strict tools,
and text/JSON/schema response formats. `ReasoningEffort` accepts the model's
supported effort levels (`instant`, `low`, `medium`, `high` in the current API).
Summary generation and waiting are independent provider controls; summaries appear
in `Message.Reasoning`, never the answer text or fabricated replay fields.
`MaxOutputTokens` maps to `max_completion_tokens`, including reasoning tokens.
When `ClientConfig.Connection` is the zero value, the adapter reads `INCEPTION_API_KEY`
without keychain fallback. An explicit source selects a named environment variable,
keychain, or callback; custom request authentication is also available.
See the [Mercury API reference](https://docs.inceptionlabs.ai/api-reference/chat/create-a-chat-completion)
and [reasoning controls](https://docs.inceptionlabs.ai/capabilities/reasoning-efforts).

OpenAI and Inception base URLs include `/v1`. Anthropic and Google use service roots.
Defaults are `https://api.openai.com/v1`, `https://api.anthropic.com`,
`https://generativelanguage.googleapis.com`, and `https://api.inceptionlabs.ai/v1`.
Explicit OpenAI `Config.BaseURL` overrides `OPENAI_BASE_URL`. For compatibility,
OpenAI also snapshots `OPENAI_ORG_ID`, `OPENAI_PROJECT_ID`, and newline-separated
`OPENAI_CUSTOM_HEADERS` (`Name: value`). Custom headers override organization/project
environment headers; the selected API key takes precedence over an ambient
Authorization header. Other providers keep their existing configuration behavior.

These snippets illustrate controls; select values supported by your model and
account. ZenLoop validates structural contradictions, while the provider validates
model-specific availability. Unsupported settings return the provider error with
no automatic retry or downgrade. Output limits include reasoning where the
provider defines them that way: a small cap can exhaust generation before any
visible answer appears.

## Extensions, diagnostics and usage

`Options.ExtraBody` accepts in-memory `map[string]json.RawMessage` for newer
provider fields. Keys follow the provider's request JSON names. Nested objects
merge only at disjoint leaves; duplicate leaves fail configuration. ZenLoop-owned
history, prompts, tools, model, output limits, storage and execution lifecycle
fields cannot be overridden. Google generation extensions belong under
`generation_config`. Extensions do not enable hosted tools or new response kinds;
unsupported generated actions still stop the run before any local tool executes.

`ModelEnd` events expose readable `Reasoning` plus `Metadata`: response ID, model,
service tier, native stop reason/status, effective OpenAI reasoning context,
Anthropic input transformations and OpenAI cache diagnostics when returned. Callbacks
receive independent copies of mutable diagnostics and token counters. Unsupported
native replies are retained for inspection in failed histories when available;
they are not eligible for automatic continuation.

`Usage` retains the original provider-native input/output/total counts and adds
optional `ReasoningTokens`, `CachedInputTokens`, and `CacheWriteTokens`. Nil means
unreported; an explicit zero remains distinguishable. OpenAI reasoning is a subset
of its output count. Google reports thought tokens separately from output tokens;
its supplied total is authoritative, and the fallback includes separately reported
thought tokens. Inception maps prompt/completion/total usage and reasoning/cache
details; nested detail fields take precedence over legacy flat fields, and
reasoning tokens are already included in completion totals. Anthropic includes thinking in output but does not generally report
a separate reasoning count. Detail counters sum only reported values across model
calls and must not be added to the total again.

For display, an SDK application can read `e.Reasoning` in its `ModelEnd` callback.
ZenLoop does not log summaries or signatures automatically.

## Context changes

Retaining signatures does not make a transcript freely editable. Anthropic's
preserved-thinking checks can bind reasoning to its preceding system prompt,
tool definitions and conversation prefix. A dynamic system-prompt callback that
changes the top-level prompt can therefore invalidate old reasoning. Keep that
prefix stable on affected models; provider-supported appended system updates or
explicit compaction need a provider-aware context boundary. Applications can select,
remove, and reorder working context through the SDK. The optional
[compaction helper](../03-runtime/04-context-compaction.md) performs an explicit, lossy context reset only
when supported by the selected adapter. Ordinary replay never silently removes
invalidated reasoning; unsupported resets fail without replacing history.

Optional disk transcripts support inspection only and exclude native replay data;
they cannot restore a session. Restart recovery, streaming, multimodal input/output, and hosted tools remain
outside this implementation. See the compaction documentation for supported
explicit reset boundaries and limitations.

## Official references

Reviewed 2026-10-30:

- [OpenAI reasoning](https://developers.openai.com/api/docs/guides/reasoning)
- [OpenAI Responses request options](https://developers.openai.com/api/reference/resources/responses/methods/create)
- [Claude thinking and signatures](https://platform.claude.com/docs/en/build-with-claude/thinking)
- [Claude preserved thinking](https://platform.claude.com/docs/en/build-with-claude/preserved-thinking)
- [Claude prompt caching](https://platform.claude.com/docs/en/build-with-claude/prompt-caching)
- [Gemini Interactions ownership and limitations](https://ai.google.dev/gemini-api/docs/interactions-overview)
- [Gemini thinking and thought signatures](https://ai.google.dev/gemini-api/docs/thinking)
- [Gemini Interactions request options](https://ai.google.dev/api/interactions-api)

## Prepared history storage

Messages prepare their text once at construction. `Message.PreparedText()` and
`Request.PreparedSystemPrompt()` expose immutable JSON spans for adapters without
decoding text. Plain text shares its original string; escaped valid UTF-8 has
one canonical quoted representation. `Text()`, `SystemPrompt()`, and editable
`Input()` projections retain their existing values but may decode and allocate.
They do not retain a second decoded cache. Invalid UTF-8 remains exactly available
through raw-text access and uses a precomputed JSON escape recipe.

Canonical tool results retain a prepared envelope, exposed through
`ToolResult.PreparedEnvelope()`. `Data()` and `Envelope()` reconstruct inspection
values on demand. Noncanonical, invalid, and absent data retain the raw compatibility
path so supplied JSON bytes and invalid-result behavior do not change. Provider
correlation and context resets share unchanged prepared payloads. Snapshots and
in-flight requests keep old storage alive until their owners release it.

See [shared storage validation](../03-runtime/05-shared-text-storage.md) for production-path measurements,
ownership limitations, and benchmark commands.

## OpenRouter

OpenRouter uses its own client and model configuration. Its model IDs are the
IDs accepted by OpenRouter, rather than the IDs used by direct provider clients.

```go
client, err := openrouter.NewClient(openrouter.ClientConfig{Connection: provider.EnvironmentConnection()})
if err != nil { return err }
m, err := client.SelectModel(openrouter.ModelConfig{
    Model: modelID,
    ReasoningEffort: "high",
    Options: openrouter.Options{
        Provider: &openrouter.ProviderOptions{
            Sort: "latency",
            RequireParameters: new(true),
        },
    },
})
if err != nil { return err }
```

The default endpoint is `https://openrouter.ai/api/v1`; credentials default to
`OPENROUTER_API_KEY`, read per request without keychain fallback. Explicit
credentials, request authentication callbacks, HTTP clients, gateways, and base
URLs follow the other adapters' contracts. OpenAI environment settings are not
inherited. Run `go run ./sdk/examples/providers/openrouter` with a prompt on stdin and
`ZENLOOP_MODEL` set to an OpenRouter model ID.

The adapter uses non-streaming Responses with full stateless replay of native
output items. It supports text, image input, function tools, structured
output, and reasoning replay. Use `Options.Text.Format` in Go or
`model.options.text.format` in YAML for structured output. Official routes use
published model limits unless the agent sets `InputContextWindowTokens`.
Custom routes need an explicit override.

`Options.Provider` exposes optional `Order`, `Only`, `Ignore`, `AllowFallbacks`,
`RequireParameters`, `DataCollection`, `ZDR`, and `Sort` fields. OpenRouter applies
these preferences upstream. Omitted options retain OpenRouter defaults. Pointer
booleans distinguish omission from explicit false. `Sort` supports `price`,
`latency`, and `throughput`. Additional native options can use `ExtraBody`, subject
to the adapter's extension conflict and protected-field rules.

Routing preferences do not add local retries or model-discovery requests.
See the
[OpenRouter Responses API reference](https://openrouter.ai/docs/api/api-reference/responses/create-a-response),
[reasoning documentation](https://openrouter.ai/docs/guides/best-practices/reasoning-tokens),
and [routing documentation](https://openrouter.ai/docs/guides/routing/provider-selection).

## Select a different model

Set `OPENAI_API_KEY`, `OPENROUTER_API_KEY`, `ZENLOOP_MODEL` (an OpenAI model), and `ZENLOOP_NEXT_MODEL` (an OpenRouter model) before running from the repository root. The example runs one task, clears the working context, changes the session's model with `Session.Update`, and runs a second task. [Multiple models from one provider](02-provider-authentication.md#multiple-models-from-one-provider) shows the same update with two models from one client.

```sh
go run ./sdk/examples/providers
```

[Example source](../../../../../sdk/examples/providers/main.go).

## Request a structured result

[Structured results](03-structured-results.md#request-a-structured-result) shows how to supply a result schema and read the validated output.
