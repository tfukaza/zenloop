# Pagination experiment

Compare stateless result-offset rescanning, stateless source-position continuation,
and live traversal for search, glob, and sequential read. These implementations
are experimental and are not registered by the SDK or coding harness.

The offset prototype is based on `codex/memory-pagination` at `dc2902f`; the
production tools in the current workspace define ordering, host access, and file
validation. Exact enumeration applies to unchanged sources. Search validates each
complete bounded current file before publishing matches, including continuation
pages. Position cursors bypass earlier files, not current-file validation.

The experimental output is a common structured `Page` of `Entry` objects.
`MaxBytes` covers its entire serialized JSON, including cursor metadata. Read
entries contain raw text and original line numbers rather than production read's
numbered text string. This deliberately isolates continuation costs; results do
not establish performance of a production API cutover. No grep alias is added. The query subset uses Go regular expressions and relative glob patterns within an explicit scope; it does not reproduce production Search literal/case/filter options or absolute glob patterns. These experiments compare continuation strategies with each other, not a production speedup.

Live cursors are owner-bound and single-use, expire after 60 idle seconds, and
have a maximum of 16 active cursors per owner. Reuse fails rather than caching
old pages. Explicit close, cancellation and expiry release state. Stateless
cursors can replay a page. That difference is part of the design evaluation.

## Reproduce

```sh
go test -race ./experiments/pagination/...
go vet ./experiments/pagination/...
go build -o bin/pagination-probe ./experiments/pagination/cmd/probe
experiments/bench/.venv/bin/python -m unittest discover -s experiments/pagination -p 'test_*.py'
experiments/bench/.venv/bin/python experiments/pagination/measure.py --worker bin/pagination-probe --output bin/pagination-comparison --repeats 5
experiments/bench/.venv/bin/python experiments/pagination/summarize.py bin/pagination-comparison/results.json --output bin/pagination-comparison/summary.json
```

Add `--defaults` with a separate output directory to measure current production page sizes.
Use `--quick --repeats 1` for a shorter smoke run. Output directories must be new.
The controller requires the existing benchmark Python environment's `psutil`.
Fixtures are created outside the worker. Trials run serially with strategy order
rotated between repetitions; each trial launches a fresh process. Cached file
reads are not cold-disk measurements.

Direct runs measure the engines; SDK runs use deterministic fake models; HTTP
runs use the real OpenAI adapter with a local scripted server. HTTP process CPU
and memory include the fake server and its request decoder, so compare drivers
separately. Request byte counts are actual loopback request bodies, not token
counts or billing estimates. No paid inference is used. Search skip counters describe files observed by that invocation, so rescan may count earlier skipped files again; do not sum these as unique query progress. They are excluded from the entry digest and differ from cumulative filesystem work counters.

The worker reports allocations, CPU, elapsed time, lifetime high-water RSS,
per-engine I/O counters, retained cursor resources and cleanup checkpoints.
The controller samples RSS, descriptors and OS I/O where supported; unsupported
OS counters remain null. Application read bytes include cache hits and repeated
reads and are distinct from physical disk I/O. Paused heap includes uncollected
objects; idle diagnostic trials also collect a separate post-GC paused snapshot.
After-close output trackers still retain the last result, so heap is not expected
to become zero. The decimal 32,000,000-byte process target is report-only.
