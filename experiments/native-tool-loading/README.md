# Native tool loading and cache placement

This benchmark measures whether native deferred retrieval reduces whole-session
cost and latency on a fixed fictional stationery catalog. It also measures the
cost of replacing an optional leading tool directory and the cost of loading a
schema again after compaction. The earlier [tool discovery](../tool-discovery/README.md)
and [prompt placement](../prompt-placement/README.md) experiments remain separate.

Each arm gets the same file-free catalog, reference archive, and five assignments.
An assignment passes when the expected local tool executes exactly once with the
right ticket and the model returns its opaque receipt. Sessions begin with a
product lookup, repeat it without a catalog update, add a shipping service, and
then revisit both purposes. The local client registry only sees tools granted
at that point and returns actual declarations for matching search results.

| Comparison | Arms | Changed variable |
| --- | --- | --- |
| Google `retrieval` | `server`, `client`, `leading` | Hosted deferred schemas, native client search, or leading native schemas |
| Google `client-vs-leading` | `client`, `leading` | Run the client comparison without enabling hosted-search billing |
| Google `directory` | `directory-append`, `directory-rewrite` | Extend history with a short directory update or replace the leading directory. The native client catalog is identical. |
| Google `compaction` | `client-keep`, `client-reload` | Restore retrieved schemas as typed declarations across the same summary boundary or search again. Both arms use the same local registry. |
| OpenAI and Anthropic `mutation` | `inline`, `leading` | Add the same later tool in conversation or eagerly in the leading list. OpenAI uses `additional_tools`. Anthropic uses a `tool_addition` block. |

The runner uses the provider's stateless wire directly. The compaction comparison
substitutes an identical fixed summary on both arms and reseeds the retained
schemas only on `client-keep`. It isolates retention versus rediscovery costs.
SDK tests qualify
actual summary generation, signed-tail validation, typed retention, and unsafe
rollback separately. The benchmark does not include paid summarization or claim
that the SDK and wire treatments have identical costs.

## Offline qualification

```sh
python3 -m unittest discover -s experiments/native-tool-loading -p 'test_*.py' -v
python3 experiments/native-tool-loading/run.py --dry-run --provider google --comparison retrieval
python3 experiments/native-tool-loading/run.py --dry-run --provider openai --comparison mutation --size 500000
```

Tests exercise all wire treatments without credentials or a network connection.
They assert stable warm prefixes, real local search and receipt checks, typed
schema replay with unchanged signatures, separate hosted-search accounting, and
budget denial before dispatch. Dry runs show the fixed case order and reference
hashes. The default nominal sizes are 32k and 128k. The optional 500k archive
requires a model whose context and pricing cover it. Nominal sizes are generated
reference targets. Use observed provider input counts when reporting results.

## Live run

A live run requires separate spending authorization. Provide a frozen pricing
manifest for the exact model and service tier and a new output directory. Keep
all invocations within the overall approved budget. The runner reserves the
worst documented charge for one request and sends requests sequentially. Each
manifest must include the following.

- `provider`, `model`, `currency` (`USD`), `date` (`YYYY-MM-DD`), and `service_tier`.
  Request tiers are `default` or `flex` for OpenAI, `standard_only` for Anthropic,
  and `default` for Google. Use `reported_model` when the API returns a pinned
  snapshot ID different from the request ID.
- `input_ceiling`, `output_ceiling`, and `bound_source`. Use documented billing
  ceilings for the selected model and request configuration. Include billable
  thought tokens in the output ceiling when the provider reports them separately.
- `tiers`, ascending by `up_to_input`. Each row has `uncached`, `cached`,
  `written`, and `output` in USD per million tokens. Include every relevant
  long-context price band. The final band must cover the declared input ceiling.
- For the Google hosted `server` arm, `search_input_ceiling` and
  `search_bound_source`. This must bound aggregate billable internal search
  input for a single API request. One search's context limit does not bound a
  request that can perform multiple searches. If a provider-enforced aggregate
  bound is unavailable, qualify `retrieval` offline and run `client-vs-leading`
  with the approved budget.

```sh
ZENLOOP_LIVE_TESTS=1 python3 experiments/native-tool-loading/run.py --live \
  --provider google --comparison client-vs-leading --model gemini-4-neon \
  --pricing "$FROZEN_PRICING_JSON" --budget-usd "$AUTHORIZED_USD" --output "$NEW_RUN_DIR"
```

The default schedule uses two repetitions per size, rotates arm order, and does
not replace failures. Confirm eligibility before running the
mutations. The OpenAI arm requires Responses `additional_tools`, the Anthropic arm
requires hosted BM25 search and the inline tool changes beta, and the Google arms
require Interactions tool retrieval.
[OpenAI tool search](https://developers.openai.com/api/docs/guides/tools-tool-search) · [Claude inline tool changes](https://platform.claude.com/docs/en/build-with-claude/mid-conversation-system-messages) · [Gemini tool retrieval](https://aistudio.google.com/docs/tool-retrieval)

## Reading results

`manifest.json` freezes the schedule, pricing, source revision, runner hash, and
fixture hashes. `exchanges.jsonl` retains timestamped request and response
bodies, model usage, task outcomes, and per-request reservations. It excludes
credential headers. `summary.json` reports per-phase requests, local and hosted
searches, cache reads, model and task time, successes, estimated whole-session
cost, spend per success, and matched deltas. A request with unavailable accounting
stops the run and leaves its reservation visible.

Google adds `total_tool_use_tokens` to hosted-search billing at the input rate.
It reports thought tokens separately from generated output, so the experiment
also charges those at the output rate. Cached input remains separate from both.
[Gemini tool-retrieval pricing](https://aistudio.google.com/docs/tool-retrieval#pricing)

Treat an unchanged follow-up as a warm observation only with a nonzero provider
cache read. Treat zero-hit conditions as inconclusive for the hot-cache question.
Separate the pre-change, catalog-change, and post-compaction phases before
interpreting cumulative cost. Failed tasks and recovery work remain in spend.
This small screening schedule does not estimate production workload prevalence.

This retrieval matrix has offline scripted qualification. The separate
[OpenAI schema replacement benchmark](openai-schema-replacement.md) contains
live placement, replacement, and developer-amendment results.
