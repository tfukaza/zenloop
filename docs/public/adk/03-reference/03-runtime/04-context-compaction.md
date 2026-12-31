---
slug: sdk/context
api: sdk/compaction
aliases:
  - compaction
---

# Context compaction

Context management determines what the next model request sees. Token accounting and model context-window information guide compaction, but provider counting support varies. SDK compaction is opt-in; the coding harness supplies defaults. Context callbacks must honor cancellation and operate through the documented ownership boundaries. Compaction changes the working context rather than making transcript logs a resumable session store.

## Compaction settings

| API or setting | Behavior |
| --- | --- |
| `AgentCallbacks.ManageContext` | Installs the session's context management policy. |
| `compaction.Config` | Configures the trigger, budgets, and summary behavior. |
| `compaction:` in Code | Controls compaction in project settings. Code enables it by default. |
| Trigger | Code defaults to 80% of the effective model's usable input window. |

The core SDK leaves compaction **off by default**. The coding harness (`code` and
its CLI) enables it **by default**, with a trigger at 80% of the effective model's
usable input window. `sdk/compaction` implements the replaceable policy; the core
SDK does not import it. Applications can substitute pruning, retrieval,
provider-native compaction, or another policy.

## Go configuration

```go
helper, err := compaction.New(compaction.Config{
    InputWindowTokens:  96_000,
    TargetTokens:       64_000,
    KeepRecentMessages: 8,
    MaxSummaryCalls:    12,
    Logger:            logger, // Optional *slog.Logger; defaults to slog.Default().
})
if err != nil {
    return err
}
definition.Callbacks.ManageContext = helper.Compact
```

Import `github.com/tfukaza/zenloop/sdk/compaction`. Nil `Model` uses the effective
agent model on each invocation. To use another model, provide `Model` and its
`SummaryInputWindowTokens`; constructing the helper performs no model calls.
The helper is safe to share between agents and keeps no cross-agent history map.

The coding harness can load the same policy without constructing a session:

```go
manage, err := codeyaml.LoadCompaction(ctx, codeyaml.SessionConfig{
    WorkingDir:       directory,
    ResolveModel:   selectModel, // Optional; default uses compiled adapters.
    CompactionLogger: logger,
})
if err != nil {
    return err
}
definition.Callbacks.ManageContext = manage // Nil when explicitly disabled.
```

This reads the fixed `.zenloop/config.yaml` layout, applies `RootOverrides`, and
binds only an explicitly selected summary model. It does not discover subagents
or skills and does not run inference. `codeyaml.LoadSession` and `codeyaml.NewSession`
install the same policy automatically, including when the section is omitted.
For custom Go models, implement the optional `model.InputContextWindow` capability
or supply a configured input-window override.

## YAML configuration

Place the section alongside `model`, `tools`, and `limits`:

```yaml
model:
  client: openai
  id: gpt-5
  # Required for unknown models/custom endpoints without another explicit budget:
  # input_context_window_tokens: 120000
compaction:
  enabled: true # Default; set false to disable in the coder.
  # Optional fixed override of the automatic 80% trigger:
  # input_window_tokens: 96000
  # Optional replacement target (default: 70% of the trigger):
  # target_tokens: 64000
  keep_recent_messages: 8
  summary_tokens: 2048
  max_summary_calls: 12
  timeout: 120s
  # Optional additional summarization requirements:
  # prompt: Preserve deployment constraints and unresolved failures.
  # Optional separate summary model:
  # model:
  #   client: openai
  #   id: YOUR_SUMMARY_MODEL
  # summary_input_window_tokens: 64000
```

The coder computes the default trigger as `floor(0.8 * usable_input_window)`.
Models expose usable input through the optional `model.InputContextWindow`
capability without network requests. Built-in adapters have a local catalog of
known official model limits. For shared input/output context windows, they reserve
the configured maximum output first and apply any separate input ceiling. Models
with independent input budgets do not subtract output again. For example, an input-only window of 120,000 tokens gives a
96,000-token trigger. Automatic limits follow the effective model on each turn.

`model.input_context_window_tokens` explicitly supplies an **input-only** limit
and takes precedence over model-reported metadata. It is also available as
`InputContextWindowTokens` on provider configs and the harness model definition.
`compaction.input_window_tokens` directly overrides the trigger, independent of
that metadata. Explicit thresholds remain fixed when the active model changes.

Unknown IDs and alternate endpoints do not inherit guessed vendor limits. Supply
an input limit or fixed trigger, or explicitly disable compaction. Missing metadata
fails before primary inference with an actionable error. For a custom endpoint,
even a familiar vendor model name needs an explicit limit or trigger.

The same-model summarizer uses the full usable input window when available.
When the window is unavailable and a fixed trigger is configured, it uses that trigger.
A separate summary model can report its own input window, or be configured using
`compaction.model.input_context_window_tokens` or
`compaction.summary_input_window_tokens`. An unknown separate summarizer requires
one of those overrides. The model's output cap remains configured on that model.
A separate summary ceiling can override either default.

Zero optional Go fields select defaults: target 70% of the input budget; eight
recent messages; summary goal 2,048 tokens capped at a quarter of the target;
12 summary generations; 120 seconds per generation or native counting call.
For direct SDK helper construction, the summary input budget still defaults to
`InputWindowTokens`, and a separate model still requires an explicit summary input
budget. Static policy errors fail during loading; automatically derived limits
are validated against the effective model before primary inference.

Fields merge individually through the existing root/subagent configuration
inheritance rules. Compaction starts enabled in the coder; a root or child can set
`compaction.enabled: false`. A host-supplied
`codeyaml.SessionConfig.ManageContext` replaces the YAML policy for file-defined
agents. `CompactionLogger` supplies the built-in helper's logger.

Reload replaces this harness-managed callback so changes to budgets, models,
prompts, or enabled state take effect at the existing configuration-update
boundary. Supply host overrides again on reload. Other Go callbacks remain
preserved. Compiled subagent definitions remain application-owned.

## Request lifecycle and custom policies

The loop runs these steps before every primary generation:

```text
Configure -> PrepareContext -> compose prompt/tools/notices
          -> ManageContext -> validate/freeze -> BeforeModel -> Generate
```

`ManageContext` receives owned history snapshots, a complete `PreparedRequest`,
separate request-only messages, and a scoped editor. Authored instructions, tool
definitions, and live notices stay fixed during the hook. Prompt callbacks run
once. Use `PrepareWindow` to count or prepare a candidate with its projected
runtime baseline, using the same request components as primary generation.
`BeforeModel` sees the final prepared conversation.

`ContextEditor.Window()` obtains a fresh snapshot after earlier edits in the same
callback. The built-in helper refreshes its inputs this way, so a developer can
edit first and then invoke `helper.Compact(c)`. `ContextEditor.Replace(window)`
validates the whole replacement, assigns IDs to entries with empty IDs, preserves
known retained IDs, and records one transcript mutation before changing memory.
Unknown/duplicate IDs and broken tool relationships reject the replacement.
Successful earlier operations are not rolled back by a later callback failure.

`ContextMessage.Kind` labels application-generated entries. The SDK reserves
its runtime kinds for typed catalog state and task control. The helper labels
its checkpoints so a later compaction folds them into a single summary.
Message text alone cannot create a checkpoint or a runtime entry.

`Previous` describes the last successful primary request and its input/output
measurements. It may be absent or unmeasured. `RecordUsage` records auxiliary
model usage, including usage received alongside an error. It expires with the
callback, like the editor. Auxiliary usage contributes to `SessionResult.Usage`
and task-end usage but does not consume `MaxModelCalls` or produce primary model
events. Custom policies must bound their own auxiliary calls.

## Default policy

The helper combines a previous measured input prefix with estimates of appended
content only when model identity, prompt, tools, and the complete measured prefix
still match. Edits, model changes, and disappearing or changed transient notices
invalidate that reuse. Unprovable model identity also falls back to estimation.

At 80% of the input budget, it uses native request counting when supported. After
compaction, it verifies candidates natively when supported. Unsupported or unknown
counts fall back to a labeled UTF-8 byte/framing estimate. Operational counting
errors propagate. Cached-token subsets are not added twice. Estimates omit opaque
native replay and cannot guarantee that a provider accepts the request.

When the request exceeds the input budget, the helper requests a structured
checkpoint with goals, constraints, concrete values, decisions, progress, blockers,
and next actions. A custom prompt supplements the baseline instructions. It sends
reference instructions and serialized history as data, excludes opaque provider
replay, and advertises no executable tools. Malformed tool arguments remain quoted
raw text so completed tool validation failures can still be summarized.

One generation is preferred. Oversized histories are summarized in consecutive
chunks into a rolling checkpoint. Chunk boundaries prefer complete exchanges;
oversized serialized exchanges can be split into labeled UTF-8-safe fragments.
Overweight running checkpoints are recompressed under the same generation limit.

Transcript units are serialized lazily into a bounded, reusable scratch buffer.
After an accepted fragment, unread bytes shift within that private buffer.
Immutable history and requests remain unchanged, including requests retained by
callbacks or models. Temporary serialization storage scales with the largest
current exchange and the current fragment, rather than a joined copy of the
whole transcript. Tool data appears once alongside its error and work metadata;
malformed data stays quoted and retains its provider failure indication.
See [large-payload measurements](../../../../benchmarks/large-payloads/README.md) for benchmark
workloads and memory tradeoffs.

The replacement contains a checkpoint, a typed runtime baseline, and recent
messages in their original order. The helper folds catalog revisions by resource
key, dropping superseded values and removals. It presents a bounded set of
eligible IDs to the summary model, which can discard facts it judges irrelevant.
Successive compactions can offer different IDs from large catalogs.
Omitted or invalid discard decisions keep the current facts. The result contract,
records for running work, and pending task continuation are protected. The
direct OpenAI GPT-6 Luna adapter can project the surviving baseline into its
system prompt. Other adapters carry it in the conversation. The next runtime
change still appends a new entry, and an omitted resource remains discoverable
under its normal permissions.

The tail expands to keep complete tool pairs. The latest user message and
newest complete conversation unit remain protected even outside that tail.
Live notices remain in the primary request's suffix and consume input tokens.
The summary model sees the retained window and its eligible-record manifest.
If needed, at most three tightening rounds request shorter summaries and reduce
optional retained units from oldest to newest. All generations share the
`max_summary_calls` limit. No tools execute during summarization.

Only complete, nonempty assistant summaries without tool calls/results are accepted.
Cancellation, invalid/truncated responses, provider errors, exhausted budgets, or
an impossible target leave the working window unchanged by the helper. Already
received auxiliary usage is retained. Original transcript records remain archived;
The checkpoint and runtime baseline are committed with the replacement window
and survive checkpoint-based restore.

## Native reasoning and supported resets

Compaction intentionally changes the conversation prefix. The optional
`model.ContextResetter` capability lets providers prepare copied retained history
for that change. This is a lossy boundary; ordinary turns still preserve native
replay unchanged.

- OpenAI and Inception reset to visible portable text and tool exchanges.
- Anthropic removes stale thinking from copied native blocks while preserving
  other retained content. Manual-thinking active tool continuations and
  thinking-only retained turns are rejected.
- Google client retrieval carries still-relevant tool exposures in the typed
  baseline by default. The compactor folds completed searches outside the
  protected tail. The agent can search again for an eligible exposure discarded
  by the compaction model. If the retained tail requires signed Interactions
  replay that cannot be safely reset, the helper preserves the existing window
  and defers compaction.
- Custom models retaining opaque replay must implement `ContextResetter`; otherwise
  the helper rejects that reset. Models without opaque replay can use the helper
  without this capability.

These rejections occur before replacement; choose another context policy or a
supported model configuration for those histories. No reasoning signatures are
fabricated and ordinary replay conversion is unchanged.

## Logging

The helper owns structured `slog` logging. It logs attempts/completions at Info,
chunking and tightening at Debug, and failures at Error. Fields include identity,
summary model, token counts and their accuracy/source, retained-message count,
summary generation count, usage, and duration. Below-budget checks emit no Info
messages. Measurement failures are logged safely too.

Conversation text, checkpoints, credentials, and raw upstream errors are excluded
from the helper's logs. Errors returned to the caller retain their cause; an
application that logs those errors must apply its own logging policy. A supplied
logger controls routing and filtering.

## Model metadata sources

The local adapter catalog is deliberately limited to recognized model IDs and
valid dated variants of recognized aliases. It performs no discovery or credential
lookup. Operators should override it for deployment-specific limits; new unknown
models require explicit metadata until their limits are added.

Limits were checked against these official references on 2026-10-31:

- [OpenAI GPT-5](https://developers.openai.com/api/docs/models/gpt-5),
  [GPT-5.4](https://developers.openai.com/api/docs/models/gpt-5.4),
  [GPT-4.1](https://developers.openai.com/api/docs/models/gpt-4.1), and
  [GPT-4o](https://developers.openai.com/api/docs/models/gpt-4o).
- [Claude context windows](https://platform.claude.com/docs/en/build-with-claude/context-windows).
- [Gemini input and shared context budgets](https://ai.google.dev/gemini-api/docs/tokens).
- [Mercury model limits](https://docs.inceptionlabs.ai/get-started/models) and
  [Mercury/Coder context update](https://www.inceptionlabs.ai/blog/midsummer-update).
