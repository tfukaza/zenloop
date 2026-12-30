# File tools

[Pagination](pagination.go) supplies stateless continuation tokens for
[search](search.go), [glob](glob.go), and [read](read.go).

## Production position pagination

Stateless position cursors are implemented in `filetools.Search`, `Glob`, and
`ReadFile`. The coding harness and sandbox tool bridge use the same implementations.
See [coding tools](../../../docs/public/code/03-reference/03-tools/01-default-coding-tools.md) for requests, output fields, and continuation
rules, or run `go run ./sdk/examples/edit` for an offline registered-tool example.

### Contract

All three tools accept optional `cursor` and return nullable `next_cursor`.
Search/glob repeat the original query arguments. Read supplies `path` and `cursor`
only; the token continues the original explicit range or another default page.
Read retains numbered text, `next_line`, and its numbered-text byte limit.

Version-1 tokens bind the tool, query, working directory and effective limits;
encoded tokens are capped at 16 KiB. Search/glob tokens point after the last
returned entry, and cursor bytes count against serialized output limits. A result
that cannot fit with required metadata fails explicitly. A non-UTF-8 filename
cannot be a cursor boundary and returns an actionable error when continuation
would require it. No server-side cursor state, timers, caches or persistent file
handles are created.

Traversal skips earlier paths/subtrees in component-wise directory order and
preserves host access, lexical symlinks, filters and matching options. Content
search validates the entire resumed file before publishing matches. Read seeks
to a saved raw byte position, accounting for buffered read-ahead, and checks file
size/time plus Unix device/inode identity. Detected changes invalidate a consumed
or newly issued read cursor. Ordinary completed nonpaginated reads retain their
existing concurrent-read behavior. These checks do not provide snapshots.

### Production measurements

Five fresh-process repetitions of each comparison produced **280 valid trials**.
Results and call counts were checked against independent fixture-derived oracles.
The actual production tool definitions, arguments, and result JSON were retained
through SDK and real OpenAI-adapter/local-HTTP runs. No paid inference was used.

| Actual production workload | Median elapsed | Median CPU | Median allocations |
| --- | ---: | ---: | ---: |
| Search 1,000 files, 200 matches/page, direct | 19.68 ms | 20.78 ms | 2.95 MB |
| Search 1,000 files, 10 matches/page, direct | 61.53 ms | 67.28 ms | 21.96 MB |
| Glob 10,000 files, 1,000 paths/page, direct | 67.19 ms | 76.66 ms | 26.92 MB |
| Four-agent HTTP search, 200 matches/page | 57.53 ms | 242.53 ms | 40.32 MB |
| Four-agent HTTP search, 10 matches/page | 270.50 ms | 1,135.25 ms | 353.11 MB |

Allocation totals are cumulative, not retained RAM. HTTP CPU/RSS also include the
local fake server and request decoder. More pages generate more model calls and
replay more accumulated history. Four-agent native search sent 815,324 request
body bytes with default pages versus 28,055,893 bytes with ten-entry pages.

Actual read continuation versus manual `start_line` pagination, both using the
same current numbered-output tool and reading 10,000 lines in five pages:

| Driver | Manual lines | Cursor |
| --- | ---: | ---: |
| Direct elapsed | 6.37 ms | 5.78 ms |
| Four-agent local HTTP elapsed | 22.43 ms | 21.27 ms |

All **140 production cursor trials** remained below the decimal 32,000,000-byte
RSS target; their maximum was **31,424,512 bytes**. One manual-read baseline trial
reached **32,030,720 bytes**. This is a report-only target and not a guarantee for
larger histories or wider directories. Directory enumeration still materializes
sorted entries.

The production comparison also includes the original position prototype, which
uses a different output projection and narrower API. Default direct search took
19.68 ms in production versus 20.45 ms in the prototype. Ten-entry-page search took
about 61.5 ms in both, but production allocated 21.96 MB versus 19.16 MB. Do not
attribute their HTTP byte differences solely to cursor implementation: schemas,
arguments, output formatting and paths differ.

Three short before/after microbenchmark samples measured initial-page overhead.
Median numbered-read page time was 143.8 → 142.2 µs, while allocations increased
285,514 → 286,661 bytes. Sparse search measured 413.3 → 347.5 µs and
37,468 → 38,490 bytes. No-match search measured 388.4 → 398.2 µs. These short
samples are diagnostic, not evidence of a universal first-page speedup.

Production application-level file-read counters are unavailable and recorded as
null; unsupported macOS OS I/O counters also remain null. The earlier experiment
measured actual reads inside its engines, but those figures are not substituted
for production measurements. CPU, allocations, RSS and HTTP bytes are measured.

### Validation and reproduction

Independent test and implementation reviews completed with material findings
resolved. Full repository race tests, vet, and the build/isolation checks passed.
The concurrent whole-file read/write regression passed 30 race-instrumented runs.
Python sandbox tests round-trip all three cursors. Ten benchmark-controller tests
passed. Real Docker integration remains opt-in; the raw invalid-filename filesystem
regression skips on this macOS filesystem because it rejects that filename.

Run these commands from the repository root.

```sh
go test -race ./...
go vet ./...
sh scripts/check-builds.sh
go build -o bin/pagination-production-probe ./experiments/pagination/cmd/probe
experiments/bench/.venv/bin/python experiments/pagination/measure.py --worker bin/pagination-production-probe --output bin/production-pagination-rerun --production --repeats 5
```

- [Raw production comparisons](../../../bin/production-pagination/resources/results.json)
  and [summary](../../../bin/production-pagination/resources/summary.json).
- [Measured source archive](../../../bin/production-pagination/resources/source.zip)
  and [manifest](../../../bin/production-pagination/resources/manifest.json).
- [Before](../../../bin/production-pagination/before.txt) and
  [after](../../../bin/production-pagination/after.txt) microbenchmarks.
- [Final race checks](../../../bin/production-pagination/race-final.txt),
  [vet](../../../bin/production-pagination/vet-final.txt), and
  [build checks](../../../bin/production-pagination/builds-final.txt).

The earlier prototype report remains available in
[pagination evaluation](../../../docs/benchmarks/pagination/README.md). The experiment engines stay
isolated; the production tools expose one continuation strategy.
