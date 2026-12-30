# Pagination evaluation

The selected design has since been [integrated into production tools](../../../sdk/tool/files/README.md#production-position-pagination). The measurements below describe the earlier prototypes.

Recommend stateless position cursors for the first production integration. They
remove most earlier-file work without retaining traversal state between calls.
Live cursors are faster for deep directory enumeration, at a measurable idle
memory and lifecycle cost. These tradeoffs motivated the production design linked above.

The experiment compares three continuation designs without changing production
SDK tools. Reference implementation: `codex/memory-pagination` at `dc2902f`.
Reproduction commands and experimental contracts are in
[the experiment README](../../../experiments/pagination/README.md).

## Method

Each workload uses externally created files and a fresh worker process. Five
repetitions rotate strategy order. Independent fixture-derived digests verify
entry contents and ordering; exact page, model and HTTP request counts are
checked. Resource readings are report-only; incorrect results invalidate trials.

The main matrix emphasizes deep pagination with ten entries per page: first page,
two pages, 100 pages and complete enumeration. It includes many small files,
dense/sparse/long-line input, wide/nested directories, and sequential reads.
Separate default-page measurements cover production-sized result limits.

Direct runs isolate continuation and formatting. SDK runs retain actual tool
histories with deterministic fake models. Local HTTP runs additionally use the
real OpenAI adapter and a scripted loopback server. Their CPU and RSS include the
fake server and request decoding; these figures are not remote-inference latency
or an isolated production client's RSS. No paid model APIs are called.

Allocation totals are not retained heap. Lifetime high-water RSS includes startup;
paused post-GC heap diagnoses retained state. Application read bytes include OS
cache hits; physical disk I/O is unavailable on this macOS host and remains null.
First-page timing measures the engine call, not the complete model/tool roundtrip.

## Results

All **990 fresh-process trials passed**: 705 ten-entry-page trials and 285
production-sized-page trials, five repetitions per group. Numbers below are
medians on Apple M4, macOS, Go 1.27.3. Times are milliseconds; bytes read are
actual application reads, including read-ahead and repeated validation.

| Complete default-page workload | Rescan | Position | Live |
| --- | ---: | ---: | ---: |
| Search 1,000 files, 200 results/page: elapsed | 50.17 | 21.49 | 19.93 |
| Same search: CPU | 51.59 | 21.94 | 19.91 |
| Same search: source bytes read | 3,166,216 | 1,058,216 | 1,058,216 |
| Glob 10,000 files, 1,000 paths/page: elapsed | 130.76 | 70.51 | 34.61 |
| Read 10,000 lines, 2,000 lines/page: elapsed | 9.74 | 9.50 | 9.54 |
| Same read: source bytes read | 701,432 | 304,112 | 210,000 |
| Four-agent local HTTP search: elapsed | 95.95 | 48.31 | 46.62 |

Position reduces repeated file I/O even where formatting dominates elapsed time.
The read measurements do not establish a useful default-page latency improvement.

| 100 pages of 10 entries, direct engine | Rescan | Position | Live |
| --- | ---: | ---: | ---: |
| Many-file search: elapsed | 647.3 | 59.5 | 18.8 |
| Many-file search: bytes read | 53,331,346 | 1,158,346 | 1,158,346 |
| Dense single-file search: elapsed | 21.3 | 20.0 | 19.4 |
| Dense single-file search: bytes read | 21,400,000 | 21,400,000 | 21,400,000 |
| Wide-directory glob: elapsed | 443.0 | 396.6 | 7.9 |

The equal dense-file reads are required by full-file validation. Position still
reenumerates ancestor directories; live traversal avoids that repeated work.

Paused 16-owner wide-directory searches retained **0.87 / 0.88 / 14.22 MiB** of
post-GC heap for rescan / position / live. Their maximum process RSS was
**35.38 / 35.25 / 36.44 MiB**: every design exceeded the decimal 32 MB target
under this stress workload. Stateless cursors release directory arrays between
calls, but concurrent directory enumeration can still cause transient peaks.
Median CPU during the one-second idle interval was below 0.2 ms for each strategy;
there is no engine polling loop.

All four-agent SDK and local-HTTP trials stayed below 32,000,000 bytes. Their
highest observed process peak was **29,196,288 bytes (27.84 MiB)**. This is a
bounded fixture result, not a guarantee for arbitrary histories or directories.

Pagination does not itself reduce network request count: each SDK P-page journey
used P tool calls and P+1 model calls; the HTTP driver made P+1 HTTP requests. For four agents and 100 pages, aggregate
HTTP request bodies were **22,773,559 / 23,660,396 / 24,374,879 bytes**. Longer
cursors are repeatedly included in retained history; position and live therefore
sent slightly more bytes despite reducing local file work. Default-page aggregate
request bodies were much smaller: **718,463 / 720,586 / 722,232 bytes**.

## Validation and evidence

Independent test and implementation reviews completed. Go race tests and vet
passed for the experiment and worker; eight controller tests and the existing
builtin/sandbox/integration tests passed. Independent raw-record auditing confirmed
all 990 results, exact call counts, zero open files/active cursors after cleanup,
and five valid trials per summary group.

- [Deep-page raw trials and manifest](../../../bin/pagination-final/results.json),
  [summary](../../../bin/pagination-final/summary.json).
- [Default-page raw trials](../../../bin/pagination-defaults/results.json),
  [summary](../../../bin/pagination-defaults/summary.json).
- [Measured source archive](../../../bin/pagination-final/source.zip) and
  [analysis follow-up](../../../bin/pagination-final/analysis-followup.json).

Both suites used the same executable. The controller gained default-page workloads
and stricter cleanup validation afterward, and summary calculation was corrected
to exclude diagnostic GC from idle CPU and include every RSS checkpoint. Those
analysis changes use already-recorded data; measured Go sources are unchanged.

## Contract and implementation limits

Search validates the complete current file before exposing matches. Position
cursors bypass earlier files but still revalidate the resumed file. Live search
keeps traversal frames and a source checkpoint, not all remaining matches.
Live read keeps its open file and buffered reader. Sorted directory entries are
materialized by every design; live cursors retain them between calls.

The experimental Page is structured, with raw read text and line numbers rather
than production read's numbered string. Its byte budget includes the whole JSON
page and cursor. Read uses a 32 KiB experimental buffer, while production currently
uses 4 KiB. Query matching covers regex search and scoped relative globs, not all
production options. Results compare these prototypes with each other; they do
not establish a production speedup.

Stateless tokens are replayable. Live tokens are owner-bound, single-use and
expire after 60 idle seconds; stale-token errors replace retries, with no cached
page. Each owner allows 16 active cursors. The multi-owner benchmark uses one
cursor per owner, and tests separately check the single-owner cap. The prototype
serializes calls within an owner; results do not establish shared-owner parallel
throughput.

Filesystems are not snapshotted. Source identity, size and modification timestamps
reject ordinary changes before seeking saved read offsets, but cannot detect all
possible changes. Search skip counters mean files observed in that invocation;
rescan can recount earlier skipped files. They are not cumulative unique progress
and are separate from measured filesystem work.

## Original integration proposal

Use stateless source-position continuation as the initial integration candidate.
Keep the current value-based Search and Glob tools and their tool names. Add
optional `cursor` input and nullable `next_cursor` output, bound to the query,
working directory and effective host limits. Resume in sorted component-wise
traversal order, preserving lexical symlink paths and complete-file validation.

For read, retain direct line ranges and `next_line`; add an optional continuation
cursor carrying byte position, line number and file identity. A cursor continues
the original range and rejects conflicting arguments or detected source changes.
Budget the cursor alongside output and reject a single unreturnable entry.

This section records the original proposal; the implemented contract is documented
in the production report linked above. Live traversal remains a
possible explicit session-owned option if its throughput advantage is worth
retained memory, stale-token behavior and lifecycle management. Do not introduce
automatic strategy switching or three production backends from this experiment.
