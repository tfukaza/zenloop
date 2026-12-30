# OpenAI benchmark for system-prompt metadata

This pilot compares the cost and latency of changing system metadata during a
session, keeping a fixed system list, retaining updates in user history, and
sending request-only system notices. The related specs cover [opt-in system
metadata](../../docs/.archive/system-prompt-metadata.md) and [retained
runtime updates](../../docs/.archive/runtime-context.md).

## Workload

| Arm | Where the routing list appears |
| --- | --- |
| Rewritten system | Current snapshot in system `instructions` on every request. |
| Fixed system | Initial snapshot stays in `instructions` for the session. When the list changes, a late request-only notice supplies the current revision. |
| Retained user | Current snapshot is appended to retained user history when it changes. Simulated compaction carries the latest snapshot verbatim. |
| Request-only | Current snapshot is sent as a user-role `[System notice]` at the end of the request. |

The fixed-system arm gets the latest update so it can meet the same routing
contract. A fixed list alone is the unchanged phase, where carrying the same
system text across calls is intentional. The follow-up runs the fixed-system
and request-only arms with notices sent only on routing calls. Receipt calls
end in the tool result.

Each trial runs five tickets in sequence. It starts with a fresh namespace, then
repeats with unchanged metadata, changes the channel and agent, introduces a
native tool definition without changing the metadata, and replaces history with
a short checkpoint. The checkpoint is fixed synthetic input. Live summarizer
cost and behavior are outside the pilot. Existing SDK compaction tests separately
verify preservation of the real request-only suffix.

The Responses payload follows ZenLoop's `instructions`, native `tools`, and
stateless `input` layout. The fixture uses published ZenLoop documentation as a
retained reference and a synthetic `publish` function that checks both IDs and
the ticket. It records a deterministic receipt locally. Each task requires the
right call and exact receipt. An extra call or wrong receipt fails the task and
stops that trial. No messages are sent to a real broker. Four blocks balance arm
order. Every arm in a block gets the same fictional routes and tasks.

Pin `gpt-5.4-mini-2026-03-17`, standard service tier, reasoning effort `none`, and
128 maximum output tokens. The initial requests reported zero cached tokens.
Stable follow-up requests demonstrate warm reuse. Provider input includes cache
reads. Standard USD per million tokens on November 28, 2026 Pacific time was
$0.75 uncached input, $0.075 cached input, and $4.50 output. Costs below are usage
estimates. Latency measures full HTTP response time on one serial connection.
[Model and pricing](https://developers.openai.com/api/docs/models/gpt-5.4-mini) ·
[Prefix behavior](https://developers.openai.com/api/docs/guides/keep-prefix-unchanged)

## Pilot results

| Arm | Passed / scheduled | Requests | Input / cached tokens | Spend | Spend per pass | Median request |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Rewritten system | 20/20 | 40 | 158,904 / 93,184 | $0.06137 | $0.00307 | 824 ms |
| Fixed system + repeated notices | 14/20 | 32 | 138,324 / 102,144 | $0.03900 | $0.00279 | 809 ms |
| Retained user | 20/20 | 40 | 160,006 / 114,176 | $0.04799 | $0.00240 | 849 ms |
| Repeated request-only notices | 6/20 | 20 | 96,606 / 65,536 | $0.03165 | $0.00528 | 837 ms |

The initial run spent **$0.18002**. Fixed system failed 2 of 16 attempted tasks
and skipped four downstream tasks. Request-only failed 4 of 10 attempted tasks
and skipped ten downstream tasks. All six failures were on receipt generation.
The outputs included duplicate or unexpected function calls and empty text.
Raw spend and median latency from incomplete trials describe fewer calls.

### What happened when the list changed

The first routing request at each stage provides the direct placement comparison.
Cost is the mean across the listed first requests. Latency is the median.

| Placement | First unchanged follow-up cached tokens | First metadata-change cached tokens | Metadata-change cost | Metadata-change latency |
| --- | ---: | ---: | ---: | ---: |
| Rewritten system | 4,608 (4/4) | 0 (4/4) | $0.003878 | 823 ms |
| Fixed system + repeated notices | 4,608 (4/4) | 4,736 (4/4) | $0.000729 | 827 ms |
| Retained user | 4,608 (4/4) | 4,736 (4/4) | $0.000722 | 957 ms |
| Repeated request-only notices | 4,608 (4/4) | 4,736 (1/1) | $0.000666 | 1,046 ms |

Keeping the list fixed and sending updated metadata late reduced the cost of the
first changed request by **81%**, with comparable observed median latency. The
retained-user arm saved **22%** across its four completed sessions versus rewriting
`instructions`. Per-session latency varied in both directions, with a paired
median difference of −18 ms across five tasks per session. The pilot does not
establish a speed winner. Every observed first request after adding a native tool
or replacing history reported zero cached tokens. The compacted requests were
261–323 input tokens in the first run, below cache eligibility.

## Follow-up with notices scoped to routing

| Arm | Passed / scheduled | Requests | Input / cached tokens | Spend | Spend per pass | Median request |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Fixed system + routing-only notices | 20/20 | 40 | 159,720 / 110,592 | $0.05036 | $0.00252 | 898 ms |
| Request-only notices on routing calls | 20/20 | 40 | 157,970 / 108,544 | $0.05044 | $0.00252 | 829 ms |

Both delivered the right receipt for all tasks when the tool result was the last
input on receipt calls. The first request with changed metadata read 4,608 to
4,736 cached tokens in all eight trials. Across the four paired sessions,
request-only took 2.16 s, 2.02 s, and 0.30 s less in three pairs and 5.05 s more
in the fourth. This confirms similar cost and successful routing in the tested
fixture. It leaves relative latency uncertain. The follow-up cost **$0.10080**.
Across both runs, 212 generations cost an estimated **$0.28082**.

The proposed design keeps the system prompt stable and records runtime changes
in retained context. This pilot tested retained text with a hand-built
checkpoint. Long-session tests with real compaction and model-directed discard
are specified in the [long-session evaluation plan](../../docs/plans/runtime-evaluation.md#long-session-runtime-context-evaluation).

## Long context and compaction epoch

Six paired blocks extend the same OpenAI fixture with 32,000, 96,000, and
160,000 UTF-8 bytes of public ZenLoop documentation. Each size gets two blocks
with reversed placement order. For every arm, the model routes an initial
review ticket, a warm follow-up, and a ticket after the channel and agent
change. Each task requires the correct tool call and exact receipt. The native
function schema stays identical. The retained arm appends each catalog revision
before the next ticket in the conversation. The rewritten arm updates the
leading `instructions` field when the catalog changes.

After the change, each block runs a live summary call and uses the same
checkpoint and shorter reference in two independent request projections. One
carries the latest catalog in conversation. The other puts that catalog in the
new system baseline. Both append the next runtime change in conversation.
This measures the prompt layout with a real summary generation. The runner
constructs the compacted requests and does not invoke the SDK compactor.
The shared summary charge is counted once per block in experiment spend.

### Cost as the prefix grows

Mean costs below are for the first routing call after the list changes.
Measured provider input lengths use the initial routing request in each block.
Both warm follow-ups reused the prefix at all three sizes. The rewritten arm
read zero cached tokens on every changed routing call.

| Initial input | Cached input after append | Rewrite | Append | Savings per changed call | Savings |
| ---: | ---: | ---: | ---: | ---: | ---: |
| 6,710 tokens | 6,784 | $0.005415 | $0.000872 | $0.004543 | 84% |
| ~19,993 tokens | 20,096 | $0.015373 | $0.001845 | $0.013528 | 88% |
| ~32,788 tokens | 32,896 | $0.024968 | $0.002804 | $0.022164 | 89% |

Across the six pre-compaction blocks, retaining updates cost **$0.14301** and
completed 18/18 tickets. Rewriting cost **$0.22270** and completed 17/18. Its
failed call selected both old destination IDs, so the runner skipped the receipt
call for that ticket. The observed difference was **36%** across all
pre-compaction calls, including initial warm-up and the failed call. At the
largest size both arms passed every ticket and averaged **$0.03841** per
three-ticket session with retained changes and **$0.06052** with rewrites.

At the largest size, the changed routing call took a median of 1.32 s with the
retained update and 0.85 s with the rewrite. The direction varied across paired
blocks at smaller sizes. This two-repeat pilot establishes cost savings in the
observed workload and leaves the latency effect uncertain.

### Where to put the catalog after compaction

| Projection | Tasks passed | Cached / total input | Primary spend | Median primary request |
| --- | ---: | ---: | ---: | ---: |
| Carry the catalog in retained context | 18/18 | 106,880 / 137,791 | $0.03614 | 849 ms |
| Refresh the system baseline | 18/18 | 106,112 / 137,873 | $0.03681 | 808 ms |

All 12 first post-compaction routing calls were cold and all 12 warm follow-ups
hit. The two layouts differed by **$0.00067** in primary spend. The six shared
summary calls cost **$0.07638**. Both layouts supported another catalog change
as a retained message. The results support refreshing the system baseline once
at a compaction already needed for conversation size. They give no cost reason
to compact sooner for a catalog change alone. The fixture uses one routing
record. A wider catalog and repeated real SDK compactions remain qualification
work.

The long run completed **71/72 tasks** over **149 generations** and cost an
estimated **$0.51504**, including the six summaries. The three OpenAI runs cost
**$0.79586** total under the $1.00 cap.

## 500k input-token probe

GPT-6 Luna on Flex let us run one matched comparison near 500k input tokens
within the remaining budget. GPT-5.4 mini's window is 400k. The fixture is a
2.24 MB synthetic review archive followed by a routing task using the same
native `publish` schema. The input-count endpoint calibrated the seed and
pre-counted each follow-up. Requests used implicit prompt caching with a
30-minute lifetime. Long-context Flex USD per million tokens was $0.10 input,
$0.01 cache reads, $0.125 cache writes, and $0.375 output. Pricing includes the
provider-reported cache writes as a subset of input. [Model and pricing](https://developers.openai.com/api/docs/models/gpt-6-luna) · [Prompt cache accounting](https://developers.openai.com/api/docs/guides/prompt-caching)

| Request | Input tokens | Cached tokens | Cache-write tokens | Estimated cost | Full response | Correct tool call |
| --- | ---: | ---: | ---: | ---: | ---: | --- |
| Seed the cache | 499,948 | 0 | 499,945 | $0.062513 | 9.93 s | No, ticket field included the whole sentence |
| Append user-role update | 500,098 | 499,945 | 150 | $0.005035 | 8.33 s | No, both routing IDs were stale |
| Rewrite the leading system prompt | 500,046 | 0 | 500,043 | $0.062523 | 7.58 s | Yes |
| Append developer-role update | 500,098 | 499,945 | 150 | $0.005035 | 3.59 s | Yes |

The seed used the active routing IDs and failed exact ticket validation. The
follow-ups replayed that exchange with a rejected tool result and an explicit
next ticket ID. After the user-role branch returned the stale routing IDs, the
exploratory developer-role branch changed only the appended record's role. The
correct developer-role call cost **92% less** than the correct rewrite. The
500k probe cost **$0.13511** including the seed and both failures. All runs in
this benchmark series cost **$0.93096** under the $1 authorized cap.

This is one cache and role-precedence probe on GPT-6 Luna Flex. It demonstrates
that a successful cache hit can coexist with a stale routing decision. Use the
result to qualify how post-compaction updates override a prior baseline. The
probe did not run compaction or establish a latency distribution.

## Reproduce

```sh
python3 experiments/prompt-placement/run.py --qualify
python3 experiments/prompt-placement/run.py --qualify --route-only-notices
python3 experiments/prompt-placement/run.py --qualify --long-context
python3 experiments/prompt-placement/context_500k.py --qualify
```

With authorized spend and `OPENAI_API_KEY` exported, run the live pilot with a new
output directory. The follow-up gets the remaining authorized budget and adds
`--route-only-notices`. The runner reserves one full-context uncached request at
the posted rate before each serial dispatch, uses fixed trial and time limits,
and stops on uncertain accounting without retrying.

```sh
python3 experiments/prompt-placement/run.py --budget-usd 1.00 --output bin/prompt-placement-openai
```

`exchanges.jsonl` contains credential-free requests and responses, trial order,
model settings, commit, dirty state, fixture and runner hashes, and timings.
`results.json` contains per-call usage, spend, and task outcomes. The November 28
run used the dirty checkout based on `696378091bbc63fb4d29d7d8101dd0159043422a`.
Raw output and frozen runners are local under `bin/prompt-placement-openai/`
`bin/prompt-placement-openai-routing/`, and `bin/prompt-placement-openai-long/`.
For the long run, add `--long-context` and use the remaining authorized budget.
Its text-only request reservation uses serialized bytes plus a framing allowance
and maximum output, bounded by the model window.

Use `context_500k.py --budget-usd AMOUNT --output NEW_DIRECTORY` for a fresh
500k probe. To branch from an existing seed during its cache lifetime, pass
`--seed-run SEED_DIRECTORY` and the remaining authorized budget. Add
`--append-developer` for the single developer-role branch. The raw logs and
frozen runner sources are in `bin/prompt-placement-openai-500k/`,
`bin/prompt-placement-openai-500k-followup/`, and
`bin/prompt-placement-openai-500k-developer/`.
