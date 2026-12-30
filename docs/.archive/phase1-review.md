# Phase 1 review and performance evidence

Reviewed 2026-10-30. This pass retained the existing Go package layout and SDK
import paths, as requested after discussing Go conventions. `AgentSnapshot.ParentID`
is restored as explicitly requested future-subagent scaffolding. Existing-message
content replacement remains excluded.

## Review coverage and corrections

Independent subagent passes covered test design; providers, model types, and wire
utilities; and runtime lifecycle, context editing, counting, transcripts, tools,
skills, CLI, examples, and build tooling. A separate implementation review checked
the final runtime and provider changes. The benchmark adapter that appeared in
the shared workspace was reviewed without modifying that separate workstream.

The review found and corrected:

- **Repeated transcript snapshots:** original messages are logged once, with
  affected IDs/anchors for structural edits. Writes precede mutation, eliminating
  rollback snapshots. The file stays open until `Session.Close`; writes occur
  outside the agent state mutex while run/edit ownership serializes mutations.
- **Repeated validation and request copies:** structural validation reads retained
  messages directly. Schemas normalize once and then use owned container copies.
  Internal generation/counting consumes its owned request under the documented
  read-only contract; public inspection and callback projections remain isolated.
- **Counting payload corruption:** converting generation parameters into counting
  SDK types discarded native fields, omitted OpenAI input, and rounded Claude
  tool arguments. Counting now sends the original sanitized native JSON.
- **Invalid counting responses:** missing, null, or negative counts now return
  errors; an explicit zero remains a valid known count.
- **Schema number corruption:** freezing schemas now preserves JSON numbers,
  including integer constraints above `2^53`.
- **Failure accounting:** transcript failures after generation preserve consumed
  usage, stop reason, and balanced model events. Malformed assistant tool-result
  data is rejected before any tool dispatch.
- **Test failure hangs:** asynchronous model callbacks report errors and return
  rather than calling `FailNow`, which could strand run completion and cleanup.

Regression coverage checks original/edit log fidelity and exclusions, failed
mutations against a nonempty window, transcript lifecycle, validation failures,
nested ownership and numeric fidelity, concurrent count waiters, native counting
payloads, invalid counts, and model accounting when logging fails.

## Comparable fake-model benchmarks

Environment: Apple M4, macOS/arm64, Go 1.27.3. Baseline and candidate used identical
benchmark source and command, without race instrumentation or paid model calls:

```sh
go test -run '^$' \
  -bench 'Benchmark(ContextValidation|PreparedRequest|TranscriptAppend|HarnessRounds)$' \
  -benchmem -benchtime=100ms -count=3 .
```

Values below are medians of three local samples, rounded for readability. A turn
in the validation/request workload contains user input plus an assistant/tool
exchange with original argument bytes. The run workload is ten deterministic
follow-up runs; the transcript workload appends 100 messages.

| Workload | Before | After |
|---|---|---|
| Validate 1,000 turns | 641 µs; 3.41 MB; 15,015 allocations | 32.6 µs; 0 bytes; 0 allocations |
| Log 100 appended messages | 7.82 ms; 10.07 MB; 11,615 allocations | 0.498 ms; 220 KB; 850 allocations |
| Transcript bytes for those 100 messages | 5,872,447 bytes | 128,313 bytes (97.8% fewer) |
| Ten runs, logging disabled | 86.7 µs; 198 KB; 1,015 allocations | 39.3 µs; 49.7 KB; 274 allocations |
| Ten runs, logging enabled | 835 µs; 351 KB; 1,656 allocations | 230 µs; 72.3 KB; 391 allocations |
| Construct/inspect request, ten turns | 41.5 µs; 719 allocations | 24.2 µs; 483 allocations |

The 1,000-turn public request benchmark was also repeated sequentially with five
500 ms samples per version after noisy short samples. Median time was 326 µs
before and 316 µs after; allocations fell from 6,682 to 6,446. This is a modest
improvement, with almost unchanged allocated bytes (about 2.16 MB per operation).

These measurements establish reduced harness work for the stated workloads,
not universal latency improvements or a production performance budget. Large
public request snapshots still require ownership copies and are not covered by a
blanket speedup claim. The source benchmarks remain available in
[performance_test.go](../../sdk/performance_test.go).

## Validation and limits

The full race suite, vet, tagged CLI tests, and provider-isolation/build matrix
passed after the changes. Paid live API calls were intentionally excluded.
Provider model availability, live compatibility, and model quality are not proved
by these local tests. No independent review reported a remaining material finding
in the reviewed final implementation; this is not a guarantee against all defects.

Response-body capture and repeated metadata parsing in adapters remain a possible
future measured optimization. They were left unchanged to avoid expanding this
pass or weakening native replay fidelity.
