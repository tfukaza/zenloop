# Provider adapters

## Prompt caching

Prompt caching is enabled by default in every SDK adapter, including models
constructed by ZenLoop Code from Go or YAML. No CLI flag is needed. The same
defaults apply to root agents, subagents, and provider-native proxy connections.

| Provider | Default behavior |
| --- | --- |
| Anthropic | Explicit `cache_control: {type: ephemeral}` with the service's five-minute TTL. |
| OpenAI | Automatic implicit caching with Responses. |
| OpenRouter | Caching follows the selected upstream route on Responses. |
| Google | Automatic implicit caching on supported stateless Interactions requests. |
| Inception | Automatic prefix caching; no extra request fields required. |

Caching requires a matching prefix, a supported model, sufficient input length,
and an unexpired service-side entry. Enabling caching does not guarantee a hit.
OpenAI Responses, OpenRouter Responses, and Google Interactions use `store=false`.
The provider can still cache the input prefix.

### Anthropic overrides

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

ZenLoop Code's `.zenloop/config.yaml` accepts the same options:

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
requires the caller to supply the breakpoints that mode needs. ZenLoop does not
invent cache options for Google Interactions or Inception.

### Temporary notices and stable prefixes

`model.RequestInput.Messages` contains retained conversation. Its separate
`RequestOnlyMessages` field supplies a temporary suffix. `Request.Messages()`
exposes the complete ordered sequence for providers and observers;
`Request.RequestOnlyMessages()` exposes only the suffix. `Request.Input()`
returns independent editable slices with that boundary preserved. Context edits
and compaction preserve the suffix once, and token counts include it.

SDK system notices use this boundary. For ordinary Anthropic requests ZenLoop sends
automatic top-level cache control. When a temporary suffix exists, it instead
marks the last eligible retained content block, falling back to system guidance
or the last tool definition. Thinking blocks, redacted thinking, and empty text
cannot receive a breakpoint. A request without an eligible retained prefix gets
no breakpoint. Temporary notices stay outside the cached prefix and never enter
retained history. Token-count requests receive no generated cache annotations.

Cache markers change request-owned transport values; they never mutate retained
native reasoning replay. Tool order and message order remain stable. Changes to
system guidance, tools, skills, model options, or retained history can legitimately
invalidate the prefix; ZenLoop does not suppress those updates to retain a hit.

### Usage and verification

`model.Usage.InputTokens` is total input, including cached reads and writes.
`CachedInputTokens` and `CacheWriteTokens` are optional subsets; do not add them
to input again. Unknown counters remain `nil`, distinct from a reported zero.
Anthropic's wire `input_tokens` excludes cache reads and writes, so its adapter
adds those subsets to produce the normalized total. Other adapters preserve the
provider's already-inclusive input total. OpenAI also reports cache writes when
`input_tokens_details.cache_write_tokens` is present. Providers without a write
counter leave it unknown.

Normal tests use local HTTP servers. A paid, opt-in probe sends exactly three
short generations per selected provider, with a fresh stable prefix and changing
temporary notices. From the repository root, set explicit model IDs and provider environment credentials:

```sh
ZENLOOP_LIVE_TESTS=1 \
ZENLOOP_ANTHROPIC_MODEL=claude-sonnet-4-5-20250929 \
go test ./code/internal/integration -run '^TestLivePromptCaching/anthropic$' -count=1 -v
```

The probe requires `ANTHROPIC_API_KEY`. Other selections use
`ZENLOOP_OPENAI_MODEL` / `OPENAI_API_KEY`, `ZENLOOP_GOOGLE_MODEL` /
`GOOGLE_API_KEY` (or `GEMINI_API_KEY`), and `ZENLOOP_INCEPTION_MODEL` /
`INCEPTION_API_KEY`.
Anthropic must report a positive first cache write followed by positive reads.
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

See [Provider prompt caching and context limits](#provider-prompt-caching-and-context-limits) for
lifetime semantics, model limits, and the timed verification plan.

## Provider prompt caching and context limits

Research snapshot, 2026-11-20. Scope is the direct provider APIs and the
request paths used by ZenLoop. Model limits and prices below are examples.
Pin the model, endpoint, account configuration, and service tier in measurements.

### Lifetime and refresh

| API and mode | Documented lifetime | Effect of reuse |
| --- | --- | --- |
| Anthropic Messages, automatic top-level or explicit breakpoint | Default 5 minutes. Optional 1 hour. The entry becomes available when the response begins. | A hit refreshes the entry for its configured lifetime at the cache-read rate. The timer applies to the cached prefix ending at the breakpoint. [Claude prompt caching](https://platform.claude.com/docs/en/build-with-claude/prompt-caching) |
| OpenAI Responses, GPT-5.6 and later | Default 30 minutes of minimum cache-read pricing coverage. Optional 12 hours on supported Responses models. The provider may retain an entry longer. | A 30-minute read extends coverage to at least 30 minutes from the read and preserves any later existing expiry. Reading 12-hour coverage does not restart a 12-hour clock. Minimum billing coverage and actual KV reuse or latency are distinct. [OpenAI lifetime rules](https://developers.openai.com/api/docs/guides/prompt-caching#cache-lifetime) |
| OpenAI Responses, GPT-5.5 family | Extended retention only, typically around 30 minutes and up to 24 hours. | The guide gives no sliding refresh guarantee. [OpenAI lifetime rules](https://developers.openai.com/api/docs/guides/prompt-caching#cache-lifetime) |
| OpenAI Responses, earlier models | In-memory entries typically survive 5–10 minutes of inactivity, up to one hour. Where supported, extended retention is typically around 30 minutes and up to 24 hours. On models supporting both, the documented default depends on the organization's Zero Data Retention configuration. | In-memory guidance describes inactivity. The guide provides no precise reset rule or guaranteed 24-hour sliding window. [OpenAI lifetime rules](https://developers.openai.com/api/docs/guides/prompt-caching#cache-lifetime) |
| Gemini Developer API, implicit | Google recommends sending requests sharing a prefix close together. It publishes no fixed lifetime or savings guarantee. | No documented reset rule. Measure observed hit rates by request gap. [Gemini caching](https://aistudio.google.com/docs/caching) |
| Gemini Developer API, explicit cached content | Named resource with an expiry, managed via TTL or an absolute expiration timestamp. The legacy GenerateContent caching guide documents a one-hour default. | The API exposes an explicit expiry update. Treat the returned expiry as authoritative and do not assume generation calls extend it. Interactions does not support these explicit resources. [Caching resource API](https://aistudio.google.com/api-reference/caching) · [Interactions limitations](https://aistudio.google.com/docs/interactions-overview) |

### Eligibility and cost

- **Anthropic.** The prefix is ordered tools, system, then messages. Edits before a
  breakpoint can prevent reuse at that breakpoint. The lookup searches a bounded
  range of content blocks before a breakpoint, so long tool loops can lose a
  usable match even inside the TTL. Sonnet 4.6 requires 1,024 cacheable tokens.
  Writes cost 1.25× base input for five minutes and 2× for one hour. Sonnet 4.6
  reads cost 0.1×. Read prices vary by model.
  [Claude prompt caching](https://platform.claude.com/docs/en/build-with-claude/prompt-caching)
- **OpenAI.** GPT-5.6 and later require 1,024 eligible tokens. A shared textual
  prefix needs a matching saved boundary. In particular, implicitly writing
  through a dynamic user message can leave a stable shorter prefix without a
  saved breakpoint. On GPT-6.2, top-level Responses instructions are appended
  after input and billed at the uncached rate. For GPT-6.2 Sol, short-context
  Standard reads are 0.05× base input, with 30-minute and 12-hour writes at
  1.25× and 2.5×. Earlier models have different routing, eligibility, and
  pricing. Keep the cache key stable when evaluating models that use it for routing.
  [OpenAI prompt caching](https://developers.openai.com/api/docs/guides/prompt-caching) ·
  [OpenAI pricing](https://developers.openai.com/api/docs/pricing)
- **Google.** Put common content first. The current guide lists a 4,096-token
  implicit minimum for Gemini 3.8 Flash and Gemini 4. It also describes a Gemini 4
  loop rule where adding fewer than 2,050 tokens causes the last 2,050 tokens of
  the previous request to be processed at standard input rates. Explicit caching
  has storage charges separate from cached-token usage, where supported.
  [Gemini caching](https://aistudio.google.com/docs/caching) ·
  [Gemini pricing](https://ai.google.dev/gemini-api/docs/pricing)

### Context capacity and usage

| Example | Advertised capacity | Maximum output |
| --- | --- | --- |
| Claude Sonnet 4.6 | 1M combined context | 128k |
| Claude Sonnet 4.5, prior ZenLoop probe model | 200k combined context | See model-specific limit |
| Gemini 3.8 Flash | 1,048,576 input | 65,536 |
| OpenAI GPT-6.2 Sol | 1,050,000 context window | 128,000 |

[Claude context windows](https://platform.claude.com/docs/en/build-with-claude/context-windows) ·
[Gemini 3.8 Flash limits](https://aistudio.google.com/docs/models/gemini-3.8-flash) ·
[OpenAI model comparison](https://developers.openai.com/api/docs/models/compare)

Cached input still consumes model capacity. Reserve output space for a shared
context window and account for provider-specific reasoning replay. Track pricing
thresholds separately from capacity. For instance, Gemini 2.5 Pro prices input,
cached input, and output differently above 200k input, while OpenAI GPT-5.4
has a long-context price band above 272k.
[Gemini pricing](https://ai.google.dev/gemini-api/docs/pricing) ·
[GPT-5.4 pricing](https://developers.openai.com/api/docs/models/gpt-5.4)

Capture the wire counters as well as normalized ZenLoop usage. Anthropic separates
ordinary input, cache reads and cache writes, with write TTL buckets available
in the raw response. OpenAI reports cached tokens in input details and can
report cache writes. ZenLoop's stateless Google Interactions adapter reads
`total_cached_tokens`. See [ZenLoop prompt caching](#prompt-caching) for
adapter details and the previous Anthropic smoke test. Google documents implicit
caching via stateful Interactions as well. Measure stateless requests directly
before extrapolating from that path.

For metered writes, estimate input cost as ordinary tokens times their rate,
plus read tokens times their rate, plus each write bucket times its rate.
Derive ordinary tokens by subtracting the reported read and metered-write subsets
from total input. Add output, enabled tools, storage where applicable, and
compaction requests to compare total costs. Preserve absent counters as unknown.
At a 0.1× read rate, 100k fully cached tokens cost the same for that request
as 10k ordinary tokens at the same base rate and pricing band. This arithmetic
does not model the cost of creating either prefix or the quality of the result.

### Live verification plan

The existing three-request ZenLoop smoke test changes temporary notices across
generations. Its recorded Anthropic result verifies immediate reuse for one model
and fixture. It provides no timed expiration measurements. This research made
no new paid calls.

1. **Qualify the prefix.** Reuse the smoke-test path for production defaults.
   Pin the endpoint, model, account and region, request configuration, and tool
   order. Use a stable, realistic coding prefix above the model's minimum and
   a unique early marker for each independent cohort. Confirm an initial write
   where reported and a positive immediate read before interpreting timed
   misses. Use a changed-prefix control and a short, varied suffix. For modern
   OpenAI, qualify an explicitly marked stable prefix separately from defaults.
2. **Distinguish refresh from age.** For TTL T, seed matched independent prefixes.
   Give one cohort a confirmed read at 0.8T. Leave the other idle. Probe both at
   1.2T from the seed, so the refreshed cohort is still only 0.4T from its hit.
   Record request and first-response timestamps, with enough margin to avoid
   boundary races. Prefer independent prefixes for each terminal observation.
   On OpenAI 12-hour coverage, use a late read with a terminal probe more than
   30 minutes after that read and just past the original 12 hours. Hits beyond
   the minimum can reflect discretionary retention. Use read/write counts for
   billing and record latency separately.
3. **Measure undocumented behavior.** For Google's stateless Interactions and
   legacy OpenAI, sample cold and warmed cohorts at predeclared gaps such as
   30 seconds, 2, 5, 10, 30 and 60 minutes. Compare immediate and delayed hits
   without fitting a guaranteed TTL. A zero-hit immediate control leaves the
   timing question inconclusive. For Google's explicit caching, if that API path
   becomes relevant, compare resource expiry before and after use and test a
   deliberate expiry update.
4. **Test boundaries before policy.** Compare append-only history, a fresh
   session with the same shared prefix, and a rewritten history with the same
   shared prefix. Preserve eligible boundaries and log actual cache counters.
   Use three independent cohorts per condition for an initial descriptive pilot,
   randomize order where timing permits, and freeze the request limit and an
   authorized dollar ceiling before execution. Retain failures and raw usage
   with credentials excluded. Report hit fractions and cached token fractions
   separately along with pricing, estimated spend, and latency.

A later session-policy comparison needs equivalent coding tasks and verified
success criteria. Measure cost per successful task across real turn cadences,
including summary generation, re-explanation, retries, and recovery of dropped
facts. Keep the provider's capacity limit, price bands, and observed quality
as distinct measurements when choosing a compaction threshold.

See the [Sonnet 5.5 keepalive benchmark plan](../../experiments/cache-keepalive/README.md)
for the harness comparison and six-minute tool-wait pilot.
