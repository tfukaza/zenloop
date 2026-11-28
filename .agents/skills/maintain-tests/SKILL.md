---
name: maintain-tests
description: Design, review, and simplify Zenloop's Go tests around durable behavior, deterministic fake LLMs, small fixtures, and reliable execution. Use for test coverage and maintenance; new tests are unnecessary for unrelated low-impact edits.
---

# Maintain Tests

Test observable contracts with independent expectations. Read relevant code,
public contracts, existing tests, and CI before changing coverage. Keep package
cases beside their implementation and cross-component scenarios in
`code/internal/integration`. See the [development checks](../../../docs/code/usage.md#development).

## Review test design before coding

Follow the [required implementation workflow](../write-readable-go/SKILL.md#required-implementation-workflow):
design concrete tests, review them, implement, validate, then review the code.
For test-only changes, review the proposed coverage and simplifications before
editing, then inspect the resulting tests and run affected cases.

Test review examines inputs, expected outcomes, assertions, and fixtures. Identify
plausible incorrect implementations that could pass, missing relevant edge cases,
and assumptions that unnecessarily constrain implementation. Passing tests or a
coverage percentage alone do not establish that the tests are adequate.

Balance coverage with readability: retain distinct behavior and failure cases,
remove duplicate scenarios only after identifying surviving coverage, and keep
fixtures proportionate to the contract. Group related cases by behavior; extract
helpers only when they make setup and assertions clearer. Neither test count nor
shortness is a goal. Use the workflow's independent-review requirements for
substantial changes, including material revisions to their tests.

## Default to deterministic fake LLMs

Use a scripted fake LLM for harness mechanics. Given an expected request and
scenario state, it returns a predefined tool call, completion, error, or usage
record without running inference. This removes LLM cost and makes tests faster,
repeatable, and less flaky. The [benchmark](../../../experiments/bench/README.md) uses this
approach to isolate harness overhead; ordinary Go tests need not run its servers
or install its dependencies.

Choose the smallest boundary that exercises the contract:

- For core behavior, supply a small fake `model.Model` and controlled tools.
  Drive real sessions and runs to test history, scheduling, callbacks, and errors.
- For provider integration, serve scripted native responses from
  `httptest.Server` through the real provider adapter. Verify serialization,
  authentication, reasoning replay, and response handling at the HTTP boundary.
- For pure rules, use direct deterministic tests. For file/process tools and
  CLI behavior, use isolated local resources and the real owned components.

Check the request fields relevant to the scenario, including expected tool
results and conversation state. Fail on unexpected requests or extra calls;
blindly returning the next response can hide harness defects. Keep scenario
state isolated per test and synchronize it when accessed concurrently. Fakes
should script external behavior, never duplicate the harness state machine.

Keep real-provider smoke tests opt-in through `ZENLOOP_LIVE_TESTS=1`, explicit
model IDs, and credentials. Obtain authorization for paid calls. Normal tests
must work without API keys or vendor network access; fake LLM tests establish
harness behavior, not real-model quality or live API compatibility.

## Assert lasting behavior

Assert outputs, history, identities, callbacks, errors, diagnostics, and documented
ordering. Prefer external test packages for SDK contracts; same-package tests
can protect meaningful internal algorithms. Derive expected answers independently
of the operation under test. Avoid assertions on private collections, helper calls,
exact generated IDs, or source spelling.

For relevant changes, protect these Zenloop contracts:

- Conversations survive tool rounds and follow-ups. Native signatures, opaque
  blocks, unknown fields, ordering, and precise arguments survive wire replay;
  readable summaries alone do not prove preservation.
- Mutating supplied options or returned snapshots cannot change retained state,
  including nested maps, slices, pointers, and raw JSON.
- Concurrency bounds and stable tool result order hold independently. Backend,
  run, and wait cancellation retain their distinct meanings; completion includes
  owned work and callbacks.
- Recoverable tool errors remain distinct from terminal provider/protocol
  failures. Exercise the next supported action, including rejection or history
  inspection when resuming is intentionally forbidden.
- Usage and defaults follow each provider's semantics. Missing optional counters
  differ from explicit zero; token subsets must not be counted twice.

Use table-driven subtests for equivalent variations while keeping distinct
contracts diagnosable. Before deleting a test, identify surviving coverage or
an obsolete contract. Preserve meaningful negative outcomes and current
regressions; remove checks that only freeze obsolete names or incidental behavior.
Do not weaken assertions or hard-code cases to obtain a passing run.

## Keep fixtures and synchronization small

Keep helpers near consumers, share repeated needs, and use `t.Helper()`.
Use `t.TempDir()` and `t.Cleanup()` for files, servers, processes, and cancellation,
including assertion failures. Ensure blocked workers can exit during cleanup;
cleanup that must finish needs a usable context. Avoid global environment and
working-directory changes in parallel tests. Report worker failures without
calling `t.Fatal` or other `FailNow` methods outside the test goroutine.

Establish readiness and completion with channels, gates, contexts, and run
signals. Bound waits and avoid settling sleeps. When elapsed time is the contract,
allow scheduler variability and explain the assertion. Seed randomized cases and
report failing inputs. Distinguish runtime defects, synchronization races, and
environment interference using requests, events, process output, and race reports.

## Validate proportionally

- Run focused packages/cases first. Use `go test -race ./...` and `go vet ./...`
  when broad validation is warranted.
- For CLI/provider registration changes, include
  `go test -tags zenloop_all ./code/cmd/zlc` and `sh scripts/check-builds.sh`.
  The script checks build combinations, examples, and vendor dependency isolation;
  it does not replace runtime tests. Keep architecture checks out of source scans.
- After moving tests, compare discovery with `go test -list .` and relevant tags.
  Repeat changed timing/concurrency cases with `-count` and `-race` as useful;
  every repetition must pass. Never hide failures with success-masking retries,
  arbitrary delays, or weaker assertions.

Add tests for meaningful gaps, not implementation details or documentation wording.
Stop after relevant checks pass unless new changes or unresolved concerns warrant
more validation. Report pre-existing failures and platform limitations separately.

For key agent-facing design choices, use [design-agentic-tests](../design-agentic-tests/SKILL.md) to define controlled success, cost, token, and latency evidence. Routine refactors do not require live experiments.
