# Prompt caching

Prompt caching is enabled by default in every SDK adapter, including models
constructed by Zenloop Code from Go or YAML. No CLI flag is needed. The same
defaults apply to root agents, subagents, and provider-native proxy connections.

| Provider | Default behavior |
| --- | --- |
| Anthropic | Explicit `cache_control: {type: ephemeral}` with the service's five-minute TTL. |
| OpenAI | Automatic implicit caching; no extra request fields required. |
| Google | Automatic implicit caching on supported stateless Interactions requests. |
| Inception | Automatic prefix caching; no extra request fields required. |

Caching requires a matching prefix, a supported model, sufficient input length,
and an unexpired service-side entry. Enabling caching does not guarantee a hit.
OpenAI Responses and Google Interactions retain `store=false`: storing a
server-managed conversation is separate from caching its input prefix.

## Claude overrides

The SDK constructor owns caching defaults. To use a one-hour cache:

```go
client, err := anthropic.NewClient(anthropic.ClientConfig{Connection: provider.EnvironmentConnection()})
if err != nil {
    return err
}
m, err := client.SelectModel(anthropic.ModelConfig{
    Model: modelID,
    Options: anthropic.Options{
        CacheControl: &anthropic.CacheOptions{Type: "ephemeral", TTL: "1h"},
    },
})
```

An omitted cache type uses `ephemeral`. Supported TTLs are `5m` and `1h`;
omitting TTL uses the service's five-minute default. Explicit SDK extension
options are merged before cache validation and defaults.

Set `Options.DisablePromptCaching: true` to opt out. This local setting is never
sent to the API and conflicts with an explicit `CacheControl` or a
`cache_control` extension value. Invalid or contradictory configuration returns
an error. Provider failures are not silently retried with caching disabled.

Zenloop Code's `.zenloop/config.yaml` accepts the same options:

```yaml
defaults:
  model:
    client: anthropic
    id: claude-sonnet-4-5-20250929
    options:
      cache_control: {type: ephemeral, ttl: 1h}
```

For an opt-out, replace `cache_control` with `disable_prompt_caching: true`.
OpenAI's native prompt-cache key, mode, retention, and TTL options remain
available through its adapter options; caller-supplied explicit-only mode still
requires the caller to supply the breakpoints that mode needs. Zenloop does not
invent cache options for Google Interactions or Mercury.

## Temporary notices and stable prefixes

`model.RequestInput.Messages` contains retained conversation. Its separate
`RequestOnlyMessages` field supplies a temporary suffix. `Request.Messages()`
exposes the complete ordered sequence for providers and observers;
`Request.RequestOnlyMessages()` exposes only the suffix. `Request.Input()`
returns independent editable slices with that boundary preserved. Context edits
and compaction preserve the suffix once, and token counts include it.

SDK system notices use this boundary. For ordinary Claude requests Zenloop sends
automatic top-level cache control. When a temporary suffix exists, it instead
marks the last eligible retained content block, falling back to system guidance
or the last tool definition. Thinking blocks, redacted thinking, and empty text
cannot receive a breakpoint. A request without an eligible retained prefix gets
no breakpoint. Temporary notices stay outside the cached prefix and never enter
retained history. Token-count requests receive no generated cache annotations.

Cache markers change request-owned transport values; they never mutate retained
native reasoning replay. Tool order and message order remain stable. Changes to
system guidance, tools, skills, model options, or retained history can legitimately
invalidate the prefix; Zenloop does not suppress those updates to retain a hit.

## Usage and verification

`model.Usage.InputTokens` is total input, including cached reads and writes.
`CachedInputTokens` and `CacheWriteTokens` are optional subsets; do not add them
to input again. Unknown counters remain `nil`, distinct from a reported zero.
Claude's wire `input_tokens` excludes cache reads and writes, so its adapter
adds those subsets to produce the normalized total. Other adapters preserve the
provider's already-inclusive input total. OpenAI also reports cache writes when
`input_tokens_details.cache_write_tokens` is present. Providers without a write
counter leave it unknown.

Normal tests use local HTTP servers. A paid, opt-in probe sends exactly three
short generations per selected provider, with a fresh stable prefix and changing
temporary notices. Set explicit model IDs and provider environment credentials:

```sh
ZENLOOP_LIVE_TESTS=1 \
ZENLOOP_ANTHROPIC_MODEL=claude-sonnet-4-5-20250929 \
go test ./code/internal/integration -run '^TestLivePromptCaching/anthropic$' -count=1 -v
```

The probe requires `ANTHROPIC_API_KEY`. Other selections use
`ZENLOOP_OPENAI_MODEL` / `OPENAI_API_KEY`, `ZENLOOP_GEMINI_MODEL` /
`GOOGLE_API_KEY`, and `ZENLOOP_MERCURY_MODEL` / `INCEPTION_API_KEY`.
Claude must report a positive first cache write followed by positive reads.
Implicit-cache providers report observed counters without assuming a guaranteed
hit. Never commit credentials or put them into the reference text.

Qualification on November 1, 2026 with `claude-sonnet-4-5-20250929`: the first
request wrote 8,493 tokens; both later requests read 8,493 tokens despite changed
notices. This verifies the cache path, not coding-task quality. The other
providers' implicit caches were checked at the HTTP boundary, without live
qualification in this run.

Provider references: [Claude prompt caching](https://platform.claude.com/docs/en/build-with-claude/prompt-caching),
[OpenAI prompt caching](https://developers.openai.com/api/docs/guides/prompt-caching),
[Gemini caching](https://ai.google.dev/gemini-api/docs/caching), and
[Inception FAQ](https://docs.inceptionlabs.ai/resources/faq).

See [Provider prompt caching and context limits](../development/provider-cache-research.md) for
lifetime semantics, model limits, and the timed verification plan.
