# OpenAI schema replacement benchmark

Run on November 30, 2026 UTC against the direct Responses API at Standard
pricing with stateless replay and implicit 30-minute prompt caching. The
fixtures used fictional stationery catalog tools. A replacement added a
required `region` field to a strict tool while preserving its name. Every call
was checked against the expected tool name and arguments. Timings include the
HTTP request and response. Charges are estimates from reported token usage.

## Startup placement and replacement

Luna used eight startup tools and roughly 4.5k input tokens. Two matched pairs
reversed the order of the two placements. Each lane ran a cold call, an
unchanged warm call, a replacement, and a follow-up. All 16 calls passed.

Sol and Terra used 17 startup tools at nominal 128k and 500k input sizes. Each
model and context size ran two matched pairs with reversed arm order. Each lane
ran a cold call, two unchanged calls, a replacement, and a follow-up using
another tool from the original roster. All 80 calls passed. Comparisons below
report means across two runs per placement. The same tools cost about three
extra input tokens up front in the inline arm. Replaying both schema versions
added roughly 130–155 input tokens after the update.

| Model | Input size | Cached tokens on replacement, top-level → inline | Session cost, top-level → inline | Replacement seconds, top-level → inline |
| --- | ---: | ---: | ---: | ---: |
| GPT-6 Luna | 4.5k | 0 → 4,584 | $0.001305 → $0.000796 | 1.45 → 1.01 |
| GPT-6.1 Terra | 128k | 0 → 127,647 | $0.3391 → $0.1862 | 2.79 → 1.98 |
| GPT-6.1 Terra | 500k | 0 → 499,585 | $2.6491 → $1.4506 | 6.72 → 3.16 |
| GPT-6.2 Sol | 128k | 0 → 0 | $0.6791 → $0.6795 | 2.09 → 3.45 |
| GPT-6.2 Sol | 500k | 0 → 0 | $5.3001 → $5.3009 | 4.72 → 4.52 |

A ~9k diagnostic forked unchanged, replacement, and new-name addition arms
from one warm prefix per model. Sol reused 9,258 tokens for the new name and
zero for the replacement. Terra reused 9,089 in both arms. Sol returned
`unavailable` for the replacement diagnostic. [OpenAI cache diagnostics](https://developers.openai.com/api/docs/guides/prompt-caching/diagnostics)

## Developer amendment in the middle of a Sol session

Three matched runs rotated arm order. Each began with two product lookups on
the original schema. After the update there were two intervening exchanges.
Separate forks tested whether Sol could list the new required fields and
whether it could send them in a real call. All 12 explanation probes passed.

| Update | Valid late call | Warm prefix reused on update |
| --- | ---: | ---: |
| Developer message with the original strict schema | 0/3 | 3/3 |
| Developer message with the original non-strict schema | 3/3 | 3/3 |
| Native same-name replacement with strict schema | 3/3 | 0/3 |
| Native versioned name with strict schema and `allowed_tools` | 3/3 | 3/3 |

The old strict declaration constrained arguments even when Sol could explain
the amendment. In three initial probes, bare replacement also caused Sol to
say an unchanged tool was unavailable. A short notice saying the other tools
remained available restored the unchanged tool call in three follow-ups. In
three additional fresh-prefix tests, the first native replacement missed the
cache with or without that notice. The second branch reused the newly warmed
prefix, so the note has evidence for tool selection and no demonstrated
first-replacement cache benefit.

The Luna trial cost $0.0042. The long-context trials and diagnostic cost
$33.24. The amendment and follow-ups cost $0.18. Including earlier prompt
placement work, estimated benchmark spend was $34.35 of the $50 cap. The
small sample and synthetic workload limit latency and reliability conclusions.
[OpenAI pricing](https://developers.openai.com/api/docs/pricing)

## Design decision and follow-up

Use native same-name `additional_tools` replacement for rare schema changes.
Keep the short notice so prior permitted tools remain discoverable and budget
for a possible prefix miss on replacement. OpenAI documents the replacement
mechanism and recommends keeping existing input items in position.
[Developer-added tools](https://developers.openai.com/api/docs/guides/compaction#developer-added-tools) · [Prefix guidance](https://developers.openai.com/api/docs/guides/keep-prefix-unchanged)

Future work could keep the SDK's canonical tool name while appending a
provider-facing `vN+1` declaration and retiring the earlier name via
`allowed_tools`. The strict Sol probe reused the warm prefix and avoided the
retired name in all three runs. Evaluate canonical routing, replay,
compaction, and accumulated schema history before deploying this strategy.
