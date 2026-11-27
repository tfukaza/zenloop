# Sonnet 5.5 live cache keepalive pilot

Four prefix sizes have a complete on-schedule pair. The 800k refresh read
the full prefix, and its cold control rewrote it. The spending guard blocked
the 800k warm resume before dispatch.

## Measured comparison

Direct Anthropic Messages API, `claude-sonnet-5-5`, five-minute TTL.
The local tool waited six minutes. The warm arm sent one zero-output
refresh at minute four. The cold arm made no intervening model call.
Costs are estimated from reported usage at the rates in the
[benchmark plan](README.md). They include uncached input and output.

| Target prefix | Refresh tokens read | Warm resume tokens read | Cold resume tokens written | Cold resume cost | Refresh + warm resume cost | Savings after seed | Savings including seed |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 10k | 10,024 | 10,024 | 10,024 | $0.025716 | $0.002855 | 88.9% | 44.5% |
| 100k | 100,005 | 100,005 | 100,009 | $0.250676 | $0.020789 | 91.7% | 45.8% |
| 200k | 200,015 | 200,015 | 200,016 | $0.500714 | $0.040827 | 91.8% | 45.9% |
| 500k | 500,017 | 500,017 | 500,017 | $1.250660 | $0.100791 | 91.9% | 46.0% |
| 800k | 800,013 | Unmeasured | 800,014 | $2.000629 | $0.080207 for refresh alone | Unmeasured | Unmeasured |

The 100k pair is from the first run. All other rows are from the follow-up
run, which repeated 10k, 200k and 500k because the original pair was late
or incomplete. Every measured resume in the table returned its tool
receipt. All five refreshes shown returned zero output and wrote zero
cache tokens. The rerun dispatched all timed requests within one second
of their scheduled time. The 500k warm resume took 1.92 seconds and its
cold counterpart took 13.21 seconds. One pair per size is insufficient
to generalize latency.

The pilot supports one refresh around four minutes for a six-minute wait,
including at 500k. The 800k result establishes that the refresh request
can read the full prefix at this size. The follow-up request and its
savings remain unmeasured. The pilot held cadence fixed and used
a fixed system breakpoint, so it does not establish the best margin
or whether replay of Zenloop's live conversation boundary behaves the same way.

## Spend and remaining sample

The follow-up staggered independent arms by 65 seconds and used
`caffeinate` to prevent macOS idle sleep. It added $11.5571 of observed
usage to the first run's $6.6271, for **$18.1842 estimated in total** plus
the unknown charge of the first connection reset, for which $1.35 was
reserved. The 800k cold resume ran first. Its measured write left
insufficient headroom for the approximately $2.10 worst-case reservation
of the warm resume. The guard stopped the run before that request. A
fresh 800k warm arm is required to complete the timed case.

Logs with raw responses and timestamps are local at
`/tmp/zenloop-sonnet55-cache-pilot.jsonl` and
`/tmp/zenloop-sonnet55-cache-completion.jsonl`. The follow-up log includes
the SHA-256 of the `SPEC.md` fixture and request hashes.

## First run observations

The pilot started November 20, 2026 Pacific time and stopped on a connection
reset during the 500k cold seed. It recorded 18 successful Messages responses
and seven verified tool receipts. The 800k arms were never attempted. The
reported responses account for an estimated $6.6271 at the plan's rates.
The interrupted request returned no usage, so its charge is unknown.

Elapsed times below are wall-clock times from receipt of the seed response to
dispatch of the subsequent Messages request. Costs include input and output
usage and exclude the initial seed write in each arm.

| Target | Cold resume | Refresh | Resume after refresh | Cold cost | Refresh plus resume cost |
| --- | --- | --- | --- | ---: | ---: |
| 10k | +609 s, rewrote 10,024 | +240 s, read 10,024 | +360 s, read 10,024 | $0.025840 | $0.003020 |
| 100k | +360 s, rewrote 100,009 | +240 s, read 100,005 | +360 s, read 100,005 | $0.250676 | $0.020789 |
| 200k | +360 s, rewrote 200,016 | +240 s, read 200,015 | +1,019 s, rewrote 200,015 | $0.500786 | $0.520852 |
| 500k | Seed connection reset | +323 s, rewrote 500,017 | +7,150 s, rewrote 500,017 | Unknown | $2.500884 |
| 800k | Unattempted | Unattempted | Unattempted | — | — |

The 100k pair met the planned timing and reduced measured post-seed charges
by 91.7%, or 45.8% including each arm's seed. The 10k arm
confirmed both reads, but the cold control ran later than planned. The 200k
refresh hit, then the resume was sent about 13 minutes after the refresh.
The 500k refresh itself was sent after five minutes. These late calls do
not establish a size-dependent miss. The cause of the wall-clock delays
was not instrumented. All four refresh responses reported zero output.

Only the four-minute refresh cadence was scheduled. The results do not
establish an optimal margin. Before another run, record scheduled versus
actual dispatch and flag missed timing windows before sending billable
refreshes. The pilot used repeated slices of `SPEC.md` to reach its target
sizes and a fixed system breakpoint. Its result applies to the measured
API request shape. A benchmark of live Zenloop transcript replay would
need to exercise the actual conversation breakpoint.

Raw API responses and timestamps are in the local run log
`/tmp/zenloop-sonnet55-cache-pilot.jsonl`.
