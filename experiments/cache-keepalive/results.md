# Sonnet 5.5 live cache keepalive pilot

All five prefix sizes have a complete on-schedule comparison. A four-minute
refresh kept the prefix warm for a six-minute tool wait at every tested
size, reducing post-seed cost by 89–92% and cost including the seed by 45–46%.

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
| 800k | 800,013 | 800,013 | 800,014 | $2.000629 | $0.160767 | 92.0% | 46.0% |

The 100k pair is from the first run. The follow-up supplied the 10k, 200k,
and 500k pairs and the 800k cold arm. The final run on November 26 supplied
the 800k warm arm using the same fixture, model, and request settings.
Every measured resume in the table returned its tool receipt. All five
refreshes shown returned zero output and wrote zero cache tokens.

The final 800k refresh went out at 240.90 seconds
after the seed response. The warm resume went out at 360.86
seconds and took 4.41 seconds to finish. The
800k cold resume in the follow-up took 15.65 seconds. These are
single-arm latency observations from different runs.

The pilot used one refresh cadence and a fixed system breakpoint.
It supports this four-minute refresh for a six-minute wait. It leaves
the optimal margin and Zenloop live conversation replay unmeasured.

## Spend and records

The first two runs recorded $18.1842 in estimated charges, plus an
unknown charge from the first connection reset, for which $1.35 was
reserved. The $20 cap stopped the second run before the 800k warm
resume. The approved $26 total cap allowed a fresh 800k warm arm,
which added $2.1613 including its seed write. Recorded charges
across all runs total **$20.3455**, plus the unknown charge.

The final raw response log is
`~/Library/Caches/zenloop/cache-keepalive/sonnet55-800k-final-2026-11-26.jsonl`.
It includes request hashes and the SHA-256 of the repeated `SPEC.md`
fixture. The first two runs were recorded under `/tmp`. Those logs
were no longer present when the final run started. The earlier
measurements in this report were recorded while they were available.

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
