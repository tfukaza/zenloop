# Claude prompt-cache refresh during tool waits

Plan and public-source review, 2026-11-20. See [live pilot results](results.md).

## What other harnesses do

| Harness | Public evidence |
| --- | --- |
| Claude Code | The official guide documents a one-hour default for the main conversation within included subscription usage and five minutes for API keys, usage credits, and cloud providers. It exposes TTL overrides. Users also report a gated `cache_touch` mechanism in builds around 2.1.296–2.1.300. Its rollout, billing, and behavior during an outstanding tool call are unverified here. [Official guide](https://code.claude.com/docs/en/prompt-caching) · [User traces](https://github.com/anthropics/claude-code/issues/102338) |
| OmO Native | Documents an opt-in timer that sends warm-up requests on the direct Anthropic endpoint. Default limits are three requests, $0.05 estimated spend per session, and a 60-second margin. The docs describe idle sessions and do not establish whether it fires during an in-flight tool call. [OmO configuration](https://github.com/praxstack/oh-my-opencode/blob/dev/docs/reference/configuration.md#anthropic-prompt-cache-lifetime) |
| OpenCode core | Built-in warming is opt-in via `warming: true`. It sends transient requests on top-level sessions at 90% of the configured cache TTL, or every four minutes without one, for up to 30 minutes by default. It defers while model requests are running. The guide does not explicitly establish behavior while a local tool is outstanding. [Warming guide](https://opencode.ai/docs/warming/) |
| Pi core | Pi 0.86 added cost-aware warming during long tool runs. Pi 1.5.1 switched the default from `streaming` to `idle`, which also warms eligible caches for up to 30 minutes between runs. The setting is available under /settings. This is independent of provider TTL selection. [Pi changelog](https://pi.dev/changelog) · [Pi 1.5.1 release](https://pi.dev/changelog/releases/1.5.1) |
| OpenCode and Pi with cortexkit/anthropic-auth | The third-party extension offers `/claude-cachekeep` for recently used hybrid-mode sessions. It documents preserving explicit anchors and using zero-output pre-warm requests. This is evidence of an extension feature, with core defaults and blocked-tool behavior outside the claim. [Extension README](https://github.com/cortexkit/anthropic-auth) |

The actively scheduled warm-up already has public precedent. Zenloop's
specific question is whether the exact prefix of an outstanding tool turn
can be refreshed cheaply and then found on resume. Use the public Messages
API mechanism. Claude Code subscription telemetry cannot price this experiment.
[Anthropic pre-warming](https://platform.claude.com/docs/en/build-with-claude/prompt-caching#pre-warming-the-cache)

## Paired pilot

Use direct Anthropic Messages, `claude-sonnet-5-5`, Standard/global pricing,
and explicit five-minute breakpoints. One pair at each target prefix size,
10k, 100k, 200k, 500k and 800k, gives a descriptive pilot. Use ordered,
non-sensitive coding fixtures and count the exact requests with the provider
token-count endpoint. Record actual sizes and payload bytes. Give each arm a
unique early marker to isolate cache entries. Verify cold writes from usage.
Freeze fixture hashes, model settings, and order before starting.

1. Both arms send a bounded generation that calls a local dummy tool once.
   Cache the stable prefix before the request-specific suffix. The tool waits
   six minutes and returns a receipt. Start timing after the tool-use response
   and record the first response and tool-start timestamps separately.
2. At minute four the treatment sends one separate, non-streaming
   `max_tokens: 0` request based on the original cache-writing request.
   Preserve the cached blocks, tools, breakpoint, thinking and effort where
   supported. Use compatible tool-choice settings and qualify that the exact
   seed request shape still hits with zero output. Never append a synthetic
   turn to the transcript or send an unresolved tool invocation as the
   keepalive's final state. The control makes no intervening request.
3. At minute six resume each arm with its actual tool result and the same
   cache boundary. Require a final response containing the receipt. Start
   the smaller pair first to qualify request shape and timing. Retain failed
   cases. A missed refresh, cold arm that hits, or ambiguous timing needs its
   own reported result. Preserve the normal resume even if the refresh misses,
   subject to the cost cap.

Use a local HTTP fixture and a fake clock to verify request construction,
one refresh per treatment, no refresh after cancellation, and one real resume
before paid inference. The existing
[immediate-reuse probe](../../code/internal/integration/prompt_caching_live_test.go)
is a reference for usage capture. If the zero-output request is incompatible
with the normal tool configuration, report that limitation and qualify any
alternate request shape separately before interpreting a timed miss.

## Cost and evidence

At published Sonnet 5.5 rates, a 5-minute write is $2.50 per million
tokens and a read is $0.10. After the initial write, expect $2.50 per million
in the cold arm and $0.20 per million in the refresh arm. The full paired
pilot is approximately $8.11 in prefix charges. The $20 cap must cover
worst-case writes, bounded outputs, and all qualification calls. Reserve
each request before dispatch, including any in flight. Stop admissions if
usage is unknown or the next reservation would exceed the cap. No retries
or replacement runs. Use at most 25 planned generation requests plus a
separately reserved small-fixture qualification. Choose concurrency based
on the account's input limits and the timing margins.
[Anthropic pricing](https://platform.claude.com/docs/en/about-claude/pricing)

Save timing, revision and dirty state, request hashes, redacted exchanges,
usage counters by request and TTL, tool receipts, and observed latency.
Report estimated charges from usage including seed, refresh, resume, and
failures. Verify zero keepalive output, a read of the intended stable
prefix at refresh and resume, and a rewrite in the control. A single
pair per size checks mechanics and cost arithmetic. A production policy
still needs representative wait distributions, cancellation rates and
cache misses. Extra refreshes are wasted if the tool never resumes or
the same prefix would still be warm when it does.
