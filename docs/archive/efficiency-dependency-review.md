# CPU, memory, and dependency review

Reviewed October 30, 2026, using Go 1.27.3 on darwin/arm64. The review covers
the core agent loop, context snapshots and lifetimes, provider serialization,
tools, skills, and the main module's dependencies. The separate `experiments/bench/` project
and concurrent CLI banner work were not changed. All measurements use local
fixtures; no paid inference was run.

## Dependency decisions

Prefer the standard library when it implements the required behavior. Provider
HTTP/JSON, cancellation, synchronization, filesystem access, subprocesses, and
test infrastructure already use it. There are no vendor SDKs. Keep external
libraries for the two formats whose required semantics the standard library
does not implement: YAML and JSON Schema validation.

| Runtime module | Decision and evidence |
| --- | --- |
| `go.yaml.in/yaml/v3 v3.0.5` | Replaces archived `gopkg.in/yaml.v3 v3.0.1`. The [official YAML organization](https://github.com/yaml/go-yaml) took over maintenance after discussions with the original author. Its stable v3 branch receives security fixes; v4 remains a release candidate at this review. The [pinned release](https://pkg.go.dev/go.yaml.in/yaml/v3@v3.0.5) uses MIT/Apache-2.0 licenses and has no module dependencies. |
| `github.com/santhosh-tekuri/jsonschema/v6 v6.0.3` | Retained. An established Apache-2.0 validator supporting drafts through 2020-12, with approximately 1,300 GitHub stars and JSON Schema test-suite coverage. [Upstream](https://github.com/santhosh-tekuri/jsonschema), [Docker Buildx's dependency](https://github.com/docker/buildx/blob/master/go.mod), and [GitLab Runner's migration](https://gitlab.com/gitlab-org/gitlab-runner/-/merge_requests/6499) provide stronger evidence than popularity alone. |
| `golang.org/x/text v0.42.0` | Retained as the validator's runtime dependency for localized errors. This is an [official Go supplementary repository](https://github.com/golang/text), under BSD-3-Clause. |

`encoding/json` can parse tool arguments but cannot enforce JSON Schema
references, combinators, numeric constraints, formats, or dialect rules. Replacing
the validator with handwritten checks would remove required behavior or create
a substantial new implementation to maintain. Zenloop compiles tool schemas
once per registry and disables external schema-resource loading.

The YAML change touches only the two internal imports, module declarations, and
checksums. Agent definitions and standard `SKILL.md` YAML frontmatter remain
compatible. Existing strict configuration, alias, duration, ownership, multiline
metadata, and progressive-loading tests were reviewed before migration.

After `go mod tidy`, the complete module graph decreased from 16 to 8 entries,
including Zenloop itself. The runtime still imports three external modules.
The removed `check`, `pretty`, and `go-internal` packages belonged to the old YAML
dependency's tests; removing them is graph cleanup, not a claimed RAM saving.
`regexp2` remains in the schema library's test graph, and `x/mod`, `x/sync`, and
`x/tools` remain graph metadata; none is imported into the CLI runtime.

For future dependencies, check required functionality, upstream stewardship,
release/security activity, adoption, license, and actual transitive imports.
Stars and a clean vulnerability scan are useful signals, not guarantees.

## Changes and measurements

Context snapshots now clone each message directly into its destination. A shared
`Message.Clone` method preserves copies of reasoning slices, tool calls, raw
argument bytes, and tool results while sharing immutable provider replay data.
This removes an extra history-sized slice and one temporary allocation for every
message in a context-window snapshot. Ownership tests use independent expected
values so a shallow copy cannot corrupt both the result and the test's oracle.

Three alternating baseline/candidate pairs, with 300 ms per sample, measured the
following medians for 1,000 seeded tool rounds (3,000 messages):

| Snapshot | Time, before → after | Allocated bytes, before → after | Allocations, before → after |
| --- | ---: | ---: | ---: |
| History | 184.5 → 147.5 µs | 1,424,898 → 1,064,450 | 3,002 → 3,001 |
| Context window | 265.5 → 167.0 µs | 1,497,608 → 1,113,602 | 6,001 → 3,001 |

Both 30-message cases also improved. These are snapshot costs, not whole-process
RSS measurements or provider-latency claims.

An initial shared-helper variant slowed prepared-request copying by about 11%.
The final private pointer helper preserves the bulk slice copy without copying
each full message again. The final prepared-request benchmark was effectively
unchanged at 310.4 to 306.1 microseconds for 1,000 tool rounds, with unchanged
allocation counts; smaller cases were also neutral. Both snapshot gains and this
broader copying path were checked before accepting the final implementation.

Expired context editors now release their references to the agent, history,
transcript callback, and caller context. Keeping an unusable editor no longer
pins that whole object graph. Expiry still joins admitted operations under the
existing scope mutex, and later calls still return `ErrEditorExpired`. A weak
reference regression test fails against the old implementation with logging both
enabled and disabled; the fix passes repeated race checks alongside the existing
pending-mutation tests.

`tool.DecodeArguments` now lets the standard JSON decoder validate the document
once, instead of first scanning it with `json.Valid`. It retains object-only
input, unknown-field rejection, exact typed numeric decoding, and rejection of
trailing data. The suffix check uses only JSON whitespace and the decoder's
input offset; it does not parse or allocate a second trailing document.

Five 300 ms samples measured small argument decoding at 441.4 to 365.0 ns/op,
641 to 625 B/op, and 8 to 7 allocations. A 64 KiB string argument improved from
124.8 to 103.0 microseconds/op with one fewer allocation; total allocated bytes
were effectively unchanged. These isolate typed decoding, excluding schema
validation and tool execution. They do not establish an end-to-end agent speedup.

## Rejected optimization

Replacing shell capture's `bytes.Buffer` with `strings.Builder` avoids copying
the captured strings, but its growth policy costs more for fragmented writes.
With both streams capped at 64 KiB and supplied in 1 KiB chunks, the trial
increased median time from 98.8 to 112.1 microseconds, allocated bytes from about
690 to 856 kB, and allocations from 21 to 29. It improved larger-chunk and small
outputs but regressed a plausible workload, so production keeps `bytes.Buffer`.
The small boundary tests and benchmark remain as useful guards.

## Remaining resource boundaries

- Complete provider responses are still read into memory without a byte cap.
  Model output-token limits and request timeouts do not impose an HTTP response
  memory bound. A response-size policy needs a separate explicit contract.
- The schema library compiles its supported draft metaschemas during package
  initialization, even for tool-free sessions. This is a fixed upstream cost;
  the review does not justify a private fork or new validation-plugin API.
- Retained runs, active conversation messages, and exact native replay consume
  memory by design. Request replay and independent callback snapshots scale with
  context size. No history truncation, pooling, cache, unsafe conversion, or
  process-wide GC tuning was introduced to disguise that cost.
- Selecting a small subset of a previously large context releases removed
  messages, but the reused ID map can retain its peak capacity. A future measured
  pruning pass can evaluate rebuilding it; no message payload leak was observed.

## Reproduce the focused measurements

```sh
go test . -run '^$' -bench 'Benchmark(MessageSnapshots|PreparedRequest)$' -benchmem -benchtime=300ms -count=3
go test ./tool -run '^$' -bench BenchmarkDecodeArguments -benchmem -benchtime=300ms -count=5
go test ./tool/builtin -run '^$' -bench BenchmarkShellCapture -benchmem -benchtime=300ms -count=5
go list -deps -f '{{if and (not .Standard) .Module}}{{.Module.Path}}{{end}}' ./cmd/zenloop | sort -u
go mod verify
```

Do not use race-instrumented benchmark timings as performance evidence.

Raw snapshot samples, tool-decoding samples, the rejected shell trial, and
credential-free source snapshots are saved locally under the ignored
[`bin/efficiency-review-20261030/`](../../bin/efficiency-review-20261030) directory.

## Validation

Test designs were reviewed before production edits. An independent reviewer
caught and corrected the snapshot test's shared-oracle weakness. Separate
implementation review approved the final cloning, argument decoding, and editor
lifetime changes. The old editor implementation failed the new retention test;
the fixed lifetime and pending-mutation cases passed ten race repetitions.

Final checks passed:

- `ZENLOOP_LIVE_TESTS=0 go test -race -count=1 ./...`
- `go vet ./...`
- `go test -tags zenloop_all ./cmd/zenloop`
- `sh scripts/check-builds.sh`
- `go mod tidy -diff` and `go mod verify`
- `go run golang.org/x/vuln/cmd/govulncheck@latest ./...`: no vulnerabilities found

The vulnerability result covers known findings in the Go vulnerability database,
not a guarantee that dependencies contain no undiscovered bugs. Runtime checks
ran on macOS; the existing CI also targets Linux.
