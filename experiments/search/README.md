# Search resource probe

This command runs the real `builtin.Search` through one or four concurrent SDK
sessions. Deterministic models request one search and verify the exact returned
paths, line numbers or matching-line counts before completing. Unexpected calls
or incorrect results fail the process. There are no inference API calls.

The controller creates fixtures before launching the worker. Each `NNN.txt` file
contains `ordinary source line\n` repeated 12,000 times, followed by `needle\n`.
Defaults are eight files. `--files` and `--lines` must match the fixture.

```sh
go build -o bin/search-probe ./experiments/search
```

The worker requires `--dir` and accepts `--agents=1|4` and
`--mode=content|files|count`. It emits one JSON `ready` record, waits for
`{"kind":"run"}` on stdin, then emits one JSON `result` record and exits. All
sessions rendezvous before entering their search tools. Results include the
logical input byte count, exact model/tool counts, allocation delta and process
high-water RSS. The controller records CPU and sampled RSS from the ready event;
startup and fixture creation are distinct costs. Memory is report-only.

The Go/ripgrep backend comparison is an optional benchmark:

```sh
go test ./sdk/tool/builtin -run '^$' -bench '^BenchmarkSearchBackends$' -benchmem -benchtime=1x -count=3
```

Its rg candidate supplies only validated bounded file snapshots on stdin and
counts parent and child CPU. Missing rg skips that optional comparison; ordinary
Search tests and production tools require no external search executable.

The permanent fresh-process controller requires the existing `psutil` dependency:

```sh
experiments/bench/.venv/bin/python experiments/search/measure.py --worker bin/search-probe --output bin/search-resources --repeats 3
experiments/bench/.venv/bin/python -m unittest discover -s experiments/search -p test_measure.py
```

Output must be a new directory. The controller creates fixtures outside the
worker, retains each trial and stderr, checks identities/counters, and reports
sampled RSS separately from the worker's lifetime high-water mark. CPU measures
ready to result; lifetime RSS includes startup. Unsupported OS I/O counters stay
null. The 32,000,000-byte target is annotated without turning resource levels into
correctness failures. This probe links SDK and builtin tools, runs one tool round,
and does not represent full CLI providers or long retained histories.
