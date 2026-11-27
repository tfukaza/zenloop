---
layout: ../../../layouts/Docs.astro
title: "Models and provider adapters"
---

# Models and provider adapters


## Example

Creates a real provider model, starts a task, and prints the answer. The function below accepts the caller’s context. Provider effort is configured beside the model ID, and the root definition is passed separately from session-wide configuration. Credentials default to `OPENAI_API_KEY`, read for each request. Set it before running; no keychain fallback is used.

```go
func example(ctx context.Context) error {
	client, err := openai.NewClient(openai.ClientConfig{})
	if err != nil {
		return err
	}
	m, err := client.SelectModel(openai.ModelConfig{Model: "gpt-6.1-sol", ReasoningEffort: "high"})
	if err != nil {
		return err
	}

	root := &sdk.Agent{
		Name: "assistant",
		Parameters: agentctx.AgentParameters{
			Model:        m,
			SystemPrompt: "Help the user with clear, practical answers.",
		},
	}
	session, err := sdk.NewSession(ctx, root, sdk.SessionConfig{})
	if err != nil {
		return err
	}
	defer session.Close(context.Background())
	err = session.Start("Suggest three steps for reviewing a small Go project.")
	if err != nil {
		return err
	}
	result, err := session.Wait(ctx)
	if err != nil {
		return err
	}
	fmt.Println(result.Text)

	return nil
}
```

<details>
<summary>Complete runnable program and setup</summary>

Run from the repository root. These examples use `gpt-6.1-sol` and make real provider requests; model output can vary. The complete program adds imports, Ctrl-C handling, bounded cleanup, and command-line error reporting.

```sh
go run ./examples/docs/first-agent
```

[Example source](https://github.com/tfukaza/zenloop/blob/main/examples/docs/first-agent/main.go)

```go
// Command first-agent demonstrates Zenloop with a real OpenAI model.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
)

func run() error {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	client, err := openai.NewClient(openai.ClientConfig{})
	if err != nil {
		return err
	}
	m, err := client.SelectModel(openai.ModelConfig{Model: "gpt-6.1-sol", ReasoningEffort: "high"})
	if err != nil {
		return err
	}

	root := &sdk.Agent{
		Name: "assistant",
		Parameters: agentctx.AgentParameters{
			Model:        m,
			SystemPrompt: "Help the user with clear, practical answers.",
		},
	}
	session, err := sdk.NewSession(ctx, root, sdk.SessionConfig{})
	if err != nil {
		return err
	}
	defer func() {
		cleanup, done := context.WithTimeout(context.Background(), 10*time.Second)
		defer done()
		if err := session.Close(cleanup); err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
	}()
	err = session.Start("Suggest three steps for reviewing a small Go project.")
	if err != nil {
		return err
	}
	result, err := session.Wait(ctx)
	if err != nil {
		return err
	}
	fmt.Println(result.Text)

	return nil
}
func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

```

</details>

model.Model is the provider-independent generation boundary. Create a provider client with NewClient, select its model with SelectModel, and pass the result to Agent.Parameters.Model. ClientConfig owns transport and authentication; ModelConfig owns generation settings. OpenAI, Anthropic, Google, Inception, and OpenRouter each expose typed options. See [advanced model selection](/docs/advanced/authentication/#multiple-models-from-one-provider) for multiple models and multiple providers.

## Detailed contract and examples

## Reasoning and provider options

Zenloop owns conversation history and tool execution. OpenAI uses Responses with
`store=false`; Gemini uses Interactions with `store=false`, full step replay and
no `previous_interaction_id`; Claude uses Messages with full content replay. Mercury
uses Chat Completions with complete native assistant-message replay.
Provider-specific options are configured in Go when constructing an adapter or
through Code's typed model configuration. Effort and level fields live beside
`Model` in adapter configs and beside `id` in harness configuration; advanced
controls remain in `Options` / `model.options`. Credential sources
are configured separately; see [credentials and CI/CD](/docs/harness/deployment/).
Prompt caching is enabled by default; see [caching defaults and verification](https://github.com/tfukaza/zenloop/blob/main/docs/prompt-caching.md).

## Reasoning state versus summaries

These are two independent outputs:

- Opaque reasoning state must survive tool calls and later turns. Zenloop retains
  OpenAI output items (including `encrypted_content`), Claude content blocks
  (including thinking signatures and redacted thinking), and Gemini interaction
  steps (including thought signatures) in immutable `Message.Replay()`. Mercury retains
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
when Claude's selected cache breakpoint receives a transport-only annotation;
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
its accepted values; Zenloop does not translate them to a common scale or enable
Anthropic thinking automatically. These fields replace the old nested effort
fields. Summaries, thinking mode, budgets, and output formats remain independent.
An explicit top-level value conflicts with the same native leaf in `ExtraBody`,
even when the values match; unrelated raw sibling fields remain supported.

OpenAI example (imports `sdk/provider/openai`):

```go
client, err := openai.NewClient(openai.ClientConfig{})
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
Zenloop retains every turn regardless. The encrypted-reasoning include setting is
kept for compatibility with older Responses implementations. Cache prewarming,
server-managed conversations and server-side compaction are not agent-loop modes.

Claude example (imports `sdk/provider/anthropic`):

```go
client, err := anthropic.NewClient(anthropic.ClientConfig{})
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

Claude also exposes manual thinking budgets, tool choice and parallel-use
restrictions, strict tools, structured output, sampling, stop sequences, service
tier and `Betas`. Supported thinking modes and sampling controls vary by model.
Manual `enabled` thinking requires a budget of at least 1,024 tokens and only
permits `auto` or `none` tool choice. Its budget must be below the output cap,
except when explicitly using the interleaved-thinking beta. Configure that beta
through `Betas: []string{"interleaved-thinking-2025-05-14"}`; its effect is
model-dependent. Adaptive interleaving needs no such beta.

`Display: "omitted"` still returns signed blocks, which Zenloop preserves even
when their text is empty. `Display: "updates"` automatically adds
`thinking-display-updates-2026-08-18`. Setting `BlockBinding` automatically adds
`thinking-binding-controls-2026-08-01`; use `PrefixMismatchBehavior: "error"` to
reject invalidated reasoning. Zenloop never changes that choice to `drop_block`
or retries after stripping signatures. Caller-supplied beta headers are retained.

Gemini example (imports `sdk/provider/google`):

```go
client, err := google.NewClient(google.ClientConfig{})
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

Gemini also exposes seed, stop sequences, text/JSON-schema output and service tier.
Interactions represents reasoning with dedicated `thought` steps, unlike
`generateContent`, which attaches `thoughtSignature` to parts. Interactions can
operate entirely with client-managed context; server-managed history is optional.
The Interactions adapter deliberately does not expose `generateContent` thinking
budgets, `includeThoughts`, or explicit caching. A `cached_content` request is
rejected because explicit caching belongs to a different API.

Mercury example (imports `sdk/provider/inception`):

```go
client, err := inception.NewClient(inception.ClientConfig{})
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

Mercury also exposes temperature, stop sequences, tool choice, strict tools,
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

OpenAI and Mercury base URLs include `/v1`; Claude and Gemini use service roots.
Defaults are `https://api.openai.com/v1`, `https://api.anthropic.com`,
`https://generativelanguage.googleapis.com`, and `https://api.inceptionlabs.ai/v1`.
Explicit OpenAI `Config.BaseURL` overrides `OPENAI_BASE_URL`. For compatibility,
OpenAI also snapshots `OPENAI_ORG_ID`, `OPENAI_PROJECT_ID`, and newline-separated
`OPENAI_CUSTOM_HEADERS` (`Name: value`). Custom headers override organization/project
environment headers; the selected API key takes precedence over an ambient
Authorization header. Other providers keep their existing configuration behavior.

These snippets illustrate controls; select values supported by your model and
account. Zenloop validates structural contradictions, while the provider validates
model-specific availability. Unsupported settings return the provider error with
no automatic retry or downgrade. Output limits include reasoning where the
provider defines them that way: a small cap can exhaust generation before any
visible answer appears.

## Extensions, diagnostics and usage

`Options.ExtraBody` accepts in-memory `map[string]json.RawMessage` for newer
provider fields. Keys follow the provider's request JSON names. Nested objects
merge only at disjoint leaves; duplicate leaves fail configuration. Zenloop-owned
history, prompts, tools, model, output limits, storage and execution lifecycle
fields cannot be overridden. Gemini generation extensions belong under
`generation_config`. Extensions do not enable hosted tools or new response kinds;
unsupported generated actions still stop the run before any local tool executes.

`ModelEnd` events expose readable `Reasoning` plus `Metadata`: response ID, model,
service tier, native stop reason/status, effective OpenAI reasoning context,
Claude input transformations and OpenAI cache diagnostics when returned. Callbacks
receive independent copies of mutable diagnostics and token counters. Unsupported
native replies are retained for inspection in failed histories when available;
they are not eligible for automatic continuation.

`Usage` retains the original provider-native input/output/total counts and adds
optional `ReasoningTokens`, `CachedInputTokens`, and `CacheWriteTokens`. Nil means
unreported; an explicit zero remains distinguishable. OpenAI reasoning is a subset
of its output count. Gemini reports thought tokens separately from output tokens;
its supplied total is authoritative, and the fallback includes separately reported
thought tokens. Mercury maps prompt/completion/total usage and reasoning/cache
details; nested detail fields take precedence over legacy flat fields, and
reasoning tokens are already included in completion totals. Claude includes thinking in output but does not generally report
a separate reasoning count. Detail counters sum only reported values across model
calls and must not be added to the total again.

For display, an SDK application can read `e.Reasoning` in its `ModelEnd` callback.
Zenloop does not log summaries or signatures automatically.

## Context changes

Retaining signatures does not make a transcript freely editable. Current Claude
preserved-thinking checks can bind reasoning to its preceding system prompt,
tool definitions and conversation prefix. A dynamic system-prompt callback that
changes the top-level prompt can therefore invalidate old reasoning. Keep that
prefix stable on affected models; provider-supported appended system updates or
explicit compaction need a provider-aware context boundary. Applications can select,
remove, and reorder working context through the SDK. The optional
[compaction helper](/docs/sdk/context/) performs an explicit, lossy context reset only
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

See [shared storage validation](https://github.com/tfukaza/zenloop/blob/main/docs/shared-storage.md) for production-path measurements,
ownership limitations, and benchmark commands.

## OpenRouter

OpenRouter uses its own client and model configuration. Its model IDs are the
IDs accepted by OpenRouter, rather than the IDs used by direct provider clients.

```go
client, err := openrouter.NewClient(openrouter.ClientConfig{})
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
inherited. Run `go run ./examples/openrouter` with a prompt on stdin and
`ZENLOOP_MODEL` set to an OpenRouter model ID.

The adapter uses non-streaming Chat Completions with text, tools, structured
output, reasoning replay, and usage. It retains complete native assistant messages,
including `reasoning_details`, separately from readable reasoning. Model
construction makes no network request. Input context capacity needs an explicit
`InputContextWindowTokens` override; it is otherwise unknown.

`Options.Provider` exposes optional `Order`, `Only`, `Ignore`, `AllowFallbacks`,
`RequireParameters`, `DataCollection`, `ZDR`, and `Sort` fields. OpenRouter applies
these preferences upstream. Omitted options retain OpenRouter defaults; pointer
booleans distinguish omission from explicit false. `Sort` supports `price`,
`latency`, and `throughput`. Additional native options can use `ExtraBody`, subject
to the adapter's extension conflict and protected-field rules.

Routing preferences do not add local retries or model-discovery requests.
Streaming, multimodal content, and hosted tools are unsupported. See the
[OpenRouter API reference](https://openrouter.ai/docs/api_reference/overview),
[reasoning documentation](https://openrouter.ai/docs/guides/best-practices/reasoning-tokens),
and [routing documentation](https://openrouter.ai/docs/guides/routing/provider-selection).


## API reference

[Exported types, fields, functions, and methods](/docs/reference/sdk/model/).


## Continue reading

- [Your first SDK agent](/docs/sdk/first-agent/)
- [Define and add tools](/docs/sdk/tool-assistant/)
- [Build a team of agents](/docs/sdk/agent-team/)
- [Sessions, agents, definitions, and tasks](/docs/sdk/runtime/)
- [Lifecycle, scheduling, and cancellation](/docs/sdk/lifecycle/)
- [Messages, history, and transcripts](/docs/sdk/history/)
- [Tools and execution](/docs/sdk/tools/)
- [Tool authoring and generation](/docs/sdk/tool-generation/)
- [Skills](/docs/sdk/skills/)
- [Subagents and retained work](/docs/sdk/subagents/)
- [Background work](/docs/sdk/background/)
- [Callbacks and events](/docs/sdk/callbacks/)
- [Runtime configuration and capability policy](/docs/sdk/configuration/)
- [Context management and compaction](/docs/sdk/context/)
- [Structured results](/docs/sdk/results/)
- [Workspaces, identities, and credentials](/docs/sdk/resources/)
- [Messaging interfaces and delivery](/docs/sdk/messaging/)
- [SDK package and API index](/docs/sdk/api/)
- [Native decision models](/docs/decisions/)
- [Image input](/docs/images/)

