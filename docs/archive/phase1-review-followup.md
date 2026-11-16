# Phase 1 follow-up code and test review

Reviewed October 30, 2026, after the system-prompt and callback-context changes.
This review applied `write-readable-go`, `write-efficient-go`, and `maintain-tests`.
Three independent agents reviewed core execution and lifecycle, provider protocols
and security, and test design. The primary reviewer covered tools, configuration,
skills, CLI composition, and the resulting implementation changes.

## Findings and fixes

| Area | Failure before the fix | Correction |
| --- | --- | --- |
| HTTP redirects | A redirect could forward a complete conversation to another origin. Gemini's API-key header followed it too. | All adapters restrict redirects to the original scheme and host/port. Same-origin redirects retain caller restrictions; the caller's HTTP client and transport are unchanged. |
| File and skill tools | Opening a FIFO could block before the regular-file check, preventing tool completion and session shutdown. Writes and skill discovery had the same problem. | Shared regular-file opening uses nonblocking Unix opens, checks the opened descriptor, and truncates only after verification. Symlinks to regular files remain supported. |
| YAML aliases | Validation repeatedly traversed shared alias subtrees, allowing a tiny document to consume exponential CPU before the YAML decoder rejected it. | Validated subtrees are memoized while active-path tracking still rejects cycles. |
| Tool argument ownership | A custom tool could mutate its raw arguments and thereby change retained history and later model requests. | Each handler receives independent argument bytes. The tool and model ownership contracts are documented. |
| Context-editor completion | A mutation blocked on transcript I/O could commit after the scope's final validation, allowing an invalid tool exchange to reach generation. | Both idle and pre-request editing scopes expire and join admitted operations before validating the final list. |
| Token-count precedence | A late preflight count could replace reported generation usage when a custom model omitted or customized the diagnostic `Source` string. | Preflight fills only an unknown cache. Reported known counts, including zero, take precedence independently of diagnostic labels. |
| OpenAI response roles | A generated native message with a user/system/developer role could be accepted as assistant output and retained for replay. | The adapter rejects non-assistant output messages before any tool execution, retaining response diagnostics and opaque native data for inspection. |

The redirect issue crosses a confidentiality boundary. The other findings affect
availability, protocol validity, ownership, or accounting. All seven reproduced
findings were fixed within the existing architecture. There are no new runtime
dependencies, locks around user files, provider retries, or compatibility layers.

Readability changes also remove an unnecessary loop in token counting, expand
dense synchronization/cursor methods, and keep callback-scope cleanup visible.
The four system-prompt sections still use native provider system inputs. Callback
snapshots, cancellation boundaries, native replay, and stable result ordering
remain intact.

## Test-case review

Regression tests cover each fix. The ownership, editor, and accounting regressions
failed against their prior implementations. Overlay runs also confirmed that the
new FIFO and alias-expansion tests fail against the saved baseline without
changing the working tree. Blocking cases run in killable subprocesses with
deadlines, so regressions cannot strand the test runner.

Existing tests were strengthened where incorrect behavior could previously pass:

- Tool batches must return the exact result count, identities, content, and call
  order. Controlled gates force out-of-order completion without depending on tool
  admission order or settling sleeps.
- A caller cancels after joining an in-flight token-count request; other callers
  still receive the shared result.
- Native replay retains two distinct reasoning turns and all intermediate tool
  results across later requests. JSON comparisons preserve exact numbers.
- HTTP handler helpers report errors without calling `t.Fatal` from server
  goroutines.
- Named-pipe tests cover reads, writes, skill discovery, skill loading, and
  symlinks. Normal symlink writes preserve the link, target permissions, and
  correct truncation.

The independent test reviewer assessed material changes before implementation
and approved the final regressions. Separate implementation review approved the
core and provider fixes; the provider reviewer also checked the primary reviewer's
YAML and file-opening changes. No review blocker remains for these fixes.

## Performance assessment

Alias validation was the concrete avoidable-computation issue. A 532-byte shared
alias document exceeded a three-second process deadline before the fix; three
local runs after the fix rejected it in approximately 0.18–0.48 milliseconds.
This demonstrates bounded traversal of that adversarial fixture, not a general
application-latency claim.

Current unit-editing helpers already borrow payloads under locks. Callback and
inspection snapshots still need ownership copies, and native reasoning must
remain intact. No evidence justified adding caches, pools, unsafe code, or extra
concurrency. A possible future measurement is eliminating the intermediate
message slice in history materialization; that should be benchmarked with long
conversations before adding another cloning API.

## Validation and remaining limits

Passed on Go 1.27.3, macOS/arm64:

```sh
ZENLOOP_LIVE_TESTS=0 go test -race -count=1 ./...
go vet ./...
go test -tags zenloop_all ./cmd/zenloop
sh scripts/check-builds.sh
go run golang.org/x/vuln/cmd/govulncheck@latest ./...
git diff --check
```

Focused concurrency and replay race tests also passed ten repetitions.
`govulncheck` v1.9.0 reported no known vulnerabilities. The scan did not change
`go.mod` or `go.sum`. All tests used deterministic models or local resources;
no paid model calls ran. Linux runtime checks remain covered by the existing CI
workflow, not by this local macOS run.

HTTP response bodies still have no byte-size ceiling. A model-request timeout
bounds duration but cannot bound response memory. Supporting untrusted endpoints
would benefit from a deliberate response-size limit and an explicit oversized
response error contract. This remains a documented hardening decision.

File tools and shell commands operate with host permissions. The regular-file
guard is not a filesystem sandbox; regular-filesystem I/O and custom Go code
still have cooperative cancellation limits. On non-Unix platforms, the fallback
checks file type before and after opening but cannot eliminate every check/open
race. These checks do not establish live-provider compatibility or prove the
absence of all security defects.

## Test balance and workflow follow-up

A subsequent review specifically checked test bloat, meaningful edge coverage,
and organization. Two independent reviewers covered core tests and provider tests;
the primary reviewer covered file/skill boundaries and the skill instructions.
Proposed test changes were reviewed before editing, then reviewed again afterward.
Production Go code did not change in this pass.

Consolidation preserved the following coverage:

| Removed duplicate cases | Surviving coverage |
| --- | --- |
| OpenAI-only body cleanup and read cancellation | Shared all-provider body ownership and cancellation tests, including partial-JSON read failure and error identity |
| Basic counting payload and Anthropic-only numeric syntax tests | Native-input counting test and shared strict-count table; both providers now exercise exact integers above `2^53` |
| Standalone pruned-original transcript test | Original-record and structural-edit test, which also verifies each original is logged once |
| Standalone failed append to an empty transcript window | Failed-edit table, retaining an explicit empty-window case alongside all existing nonempty operations |

New small tables cover exact UTF-8 byte limits, one-byte overflow, invalid limit
values, encoding, and canceled file/skill reads. Separate context-operation tests
cover successful whole-exchange movement/removal and rejected IDs without mutation.
Larger blocked-I/O fixtures remain where their size is necessary to reproduce the
race. Test discovery confirmed the intended removals and additions.

The three Go skills now explicitly require test design, review of concrete test
assertions and fixtures, implementation and validation, then review of code for
correctness, security, readability, resource efficiency, and minimal scope.
The skills also require checking redundant cases and missing edges, rather than
optimizing for either test count or brevity.

Focused race tests passed for all changed packages, and `go vet ./...`, formatting,
and skill validation passed. The full race sweep passed every package except
three CLI-banner assertions while that unrelated workstream was changing its
source and tests. After those files changed, a fresh CLI race run passed; source
hashes remained unchanged throughout that check. No banner files were edited by
this test-cleanup pass.
