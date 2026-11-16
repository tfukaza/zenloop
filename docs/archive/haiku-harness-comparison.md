# Haiku comparison: Zenloop versus Claude Code

Date: 2026-10-31. Model requested by both harnesses: `claude-haiku-4-5`. Claude Code version: 2.1.314.

## Finding

In the completed controlled comparison, both harnesses finished the repository-summary task in approximately 76 seconds. Both unedited reports contain material factual errors. This run does not establish a report-quality advantage for Claude Code, and it does not support diagnosing Zenloop's agent loop as broken.

The earlier failed Zenloop runs were substantially affected by the test configuration: an initial 12-model-call cap stopped exploration, and a later 4,096-output-token cap interrupted report generation. The 12-call cap was chosen for the smoke test; the SDK/CLI default is 32. Increasing the call cap to 32 and output allowance to 8,192 allowed the controlled Zenloop run to complete. Different runs also generated different reports, so this is evidence about limits contributing to failure, not proof that one setting explains every outcome.

This is one completed sample per harness, not a statistically reliable benchmark or a general ranking of models or harnesses.

## Setup

Both received the same user prompt and identical content snapshots of 2,104 repository source/documentation/fixture files. Snapshots were placed outside the original Git checkout. Existing project reports, credentials, caches, installed dependencies, and Git internals were excluded. Neither received a prewritten report or the previous Haiku source-excerpt continuation. The task requested actual source inspection, a 700–1,000-word report, a report readback, and no tests/builds/installations/network commands.

Claude Code retained its built-in system prompt and native Bash/Read/Write/Glob/Grep tools. User/project customizations were disabled with safe mode and explicit setting/MCP restrictions. Zenloop used its ordinary coding-harness prompt with read_file/write_file/shell. Thus this compares the harnesses as configured, including their different prompts and tool affordances; it does not isolate tool implementation from prompting.

Both had a 32-turn/call ceiling and a ten-minute wall-clock ceiling. Zenloop's per-request timeout was 300 seconds. Zenloop explicitly used an 8,192-output-token allowance; Claude Code received the corresponding output-token environment setting, but its actual outbound request cap was not captured. Claude's reported model metadata lists a 32,000-token model maximum, which does not verify the configured per-request limit. Neither completed controlled run hit its cap. Turn accounting is also harness-specific.

Claude Code used its existing Claude subscription authentication; Zenloop used the API key in the macOS Keychain. These are different auth/billing paths. The CLI requested the same model ID, and Claude's final telemetry identifies that model; identical backend sampling and request parameters were not verified. Runs executed concurrently, so wall time includes shared-machine/network variation.

## Observed results

| Measurement | Claude Code | Zenloop |
| --- | ---: | ---: |
| Exit status | 0, success | 0, complete |
| Wall-clock seconds | 75.92 | 76.09 |
| Turns / model responses | 22 | 11 |
| Tool invocations | 21 | 12 |
| Tool errors observed | 1, attempted directory read; recovered | 0 |
| Report words | 1,676 | 2,172 |
| Generated output tokens, cumulative | 5,656 | 5,859 |
| Uncached input tokens, cumulative | 110 | 182,815 |
| Cache creation input tokens | 23,304 | 0 |
| Cache read input tokens | 407,921 | 0 |
| Existing snapshot source files changed | 0 | 0 |

Both wrote the report and read it back. Both exceeded the requested report length while describing their own output as approximately 900 words. Successful tool execution and readback did not ensure factual correctness.

These input counters describe repeated requests, not a final context-window size. Claude Code processed 431,335 cumulative input tokens when uncached, cache creation, and cache reads are combined. Its effective billing differs because most input was cached. Zenloop processed 182,815 uncached input tokens and reported no cache use. Claude Code reports an estimated list-price cost of $0.1157901; there is no matched Zenloop cost measurement here, and this is not a comparison of subscription charges.

Zenloop made fewer model/tool calls in this sample. Tool sets differ, so this is descriptive rather than a claim of equivalent work per call. The nearly identical completion time is not evidence of a CPU or RAM advantage for either harness.

## Factual review of the unedited reports

Both correctly described the broad SDK/configuration-harness/CLI separation, agent-owned conversations, queued operations, retained background work, and the web console's planned status. Both also overreached beyond the source they read. Representative errors follow; this is not an exhaustive error count.

| Subject | Claude Code report | Zenloop report | Source-backed correction |
| --- | --- | --- | --- |
| Skills | Invents a `skill_use` tool and loading at context composition | Claims instruction files can be `.md`, `.py`, or `.go` | File skills use `.agent/skills/<name>/SKILL.md`, metadata discovery, and the `load_skill` tool for on-demand content. See `code/skills.go`, `sdk/skill/skill.go`. |
| Subagent files | Leaves the concrete format unclear | Claims `.agent/subagent/*.yaml` | Harness subagents are Markdown files with YAML frontmatter and prompt bodies. See `code/session.go`, `code/agents.go`. |
| Credentials | Describes host files/environment as built-in sources; omits keychain default | Describes environment/file key sources and asserts no credential leakage | Native keychain is the default; the host can configure command helpers or custom credential callbacks. Direct env/file sources in credential-reference YAML are rejected. See `cmd/zenloop/credentials.go`, `sdk/credential/keychain.go`. |
| Host shell security | Claims tools cannot escape the workspace without explicit host configuration | Implies sandboxed/isolated execution guarantees and no credential leakage | Builtin file tools use `os.Root`; the ordinary shell retains host access. Custom Go tools and host subprocesses are not confined by the file helper. See `sdk/workspace/workspace.go`, `sdk/tool/builtin/shell.go`. |
| Queue roadmap | Includes manual queue reordering as planned | Claims a phase document is missing despite its presence | Phase 1 plans inspect/edit/withdraw; queue reordering is excluded. All five web-plan documents are present. See `docs/web-ui-plan/README.md`. |
| Other implementation claims | Says transcripts use XML and model implementations maintain per-agent state | Invents a `SpawnAgent` API, implies immutable runtime root settings, and claims provider streaming support | Transcripts are JSONL; model implementations may be shared and conversation state belongs to the caller; the public method is `Session.Spawn`; `Session.Update` supports runtime changes; the model contract is non-streaming. See `sdk/transcript.go`, `sdk/model/model.go`, `sdk/background.go`, `sdk/update.go`. |

Neither report should be treated as authoritative documentation without review. Claude Code's built-in scaffolding did not prevent these errors. This does not prove Haiku alone caused them: incomplete inspection, prompt demands, tool affordances, and sampling also influence quality.

## Earlier attempts and setup issues

All attempts are retained rather than silently excluded:

- Original smoke test: Sonnet request exceeded a 120-second timeout; a later Sonnet retry was interrupted when Haiku was requested. These are not the matched Haiku comparison.
- Initial Haiku smoke test: exploration hit the chosen 12-call limit. A source-excerpt continuation later completed; it is not used as the controlled Zenloop baseline.
- First comparison: a freshly built Zenloop executable could not retrieve the keychain credential, while the previously working `go run` CLI could. The exact OS trust/ACL cause was not established. The actual comparison used the working CLI, and the initial credential failure is logged separately.
- First comparison's Zenloop run reached its 4,096-output-token cap while composing the report.
- First comparison's Claude Code run left its nested snapshot, worked in the main checkout, and generated its report there. Its native Write rejected overwriting an unread file, after which it wrote through Bash. The report was preserved and the reviewed root report was restored. This was a setup-isolation failure, not an OS security-boundary test. The external-snapshot repeat completed without modifying the reviewed root report.

No runtime or provider code was changed to improve the outcome. No full test suite or performance benchmark suite was executed.

## Practical follow-ups

1. Keep operation/call limits explicit, and distinguish exhausted budget from model/provider/transport errors. Use a sufficiently large output allowance for tool calls containing whole-file reports.
2. Evaluate shorter source-grounded tasks and verification checklists over several fresh trials before attributing report accuracy to a model or harness.
3. Consider a bounded line/range-reading file tool, so an agent can inspect a long source file without loading it all or falling back to shell commands. Claude Code already provided line-limited reads in this run.
4. Investigate explicit Anthropic prompt caching in the harness. The provider exposes `Options.CacheControl`, while this default harness run reported no cache writes/reads. Claude Code's cache use is an observed efficiency difference, not proof of a reasoning-quality difference.
5. If continuing the comparison, add multiple seeds/trials or repeated independent runs, capture effective generation parameters, and score concrete source-backed claims without editing either report first.

## Artifacts

- [Controlled metrics](../../bin/haiku-harness-comparison-20261031-182118/controlled/metrics.json)
- [Exact controlled prompt and setup](../../bin/haiku-harness-comparison-20261031-182118/controlled/experiment.json)
- [Claude Code unedited report](../../bin/haiku-harness-comparison-20261031-182118/controlled/claude-code/PROJECT_REPORT.original.md)
- [Zenloop unedited report](../../bin/haiku-harness-comparison-20261031-182118/controlled/zenloop/PROJECT_REPORT.original.md)
- [Claude Code event stream](../../bin/haiku-harness-comparison-20261031-182118/controlled/claude-code/stdout.jsonl)
- [Zenloop activity log](../../bin/haiku-harness-comparison-20261031-182118/controlled/zenloop/stderr.log)

Artifacts under `bin/` are local and ignored by Git. External snapshot paths are recorded in the setup. The root `PROJECT_REPORT.md` remains the reviewed report from the earlier smoke test.


## Follow-up: three-sentence summaries

A new pair of fresh sessions used the same frozen source manifest and the same source-inspection instructions. The user-facing output requirement changed to exactly three sentences about purpose, architecture, and current capabilities, distinguishing planned features. No file writing, report readback, or completion message was requested. Both retained their previous tool sets and limits; neither received previous report content. Claude Code additionally emitted partial-message telemetry for timing. These runs followed the earlier experiment and were not necessarily cold-cache starts.

| Measurement | Claude Code | Zenloop |
| --- | ---: | ---: |
| Successful wall-clock time | 17.88 s | 12.44 s |
| Distinct assistant model-response IDs | 7 | 5 |
| Tool invocations | 11 | 6 |
| Cumulative output tokens | 1,443 | 883 |
| Cumulative uncached input tokens | 37 | 57,676 |
| Cache creation / read input tokens | 11,465 / 91,505 | 0 / 0 |
| Final response words, including preamble | 163 | 176 |
| Existing source files changed / new workspace files | 0 / 0 | 0 / 0 |

Claude Code's own result labels the run as 12 turns, while its trace contains seven distinct assistant message IDs, some with multiple tool calls. The model-response row therefore uses trace IDs rather than equating that CLI counter with Zenloop's Generate-call count. Both runs exited successfully, with no tool errors in the successful traces.

Zenloop's last model request took 4.368 seconds. Claude Code's final response streamed for 3.805 seconds, excluding request/input-processing latency; the interval from its last tool result to final stream end was 4.707 seconds. These are explicitly different timing boundaries. In the prior report run, Zenloop's report-generation request alone took 51.002 seconds; Claude Code spent approximately 38 seconds generating its Write arguments. The short-output experiment largely removed that long generation phase.

Zenloop completed about 30% sooner in this pair, but both the number and content of exploratory calls also changed. Claude Code inspected seven files with Read and searched other files with Bash; Zenloop bundled shell excerpts and batched three full-file reads. This is an end-to-end task comparison, not a fixed-work microbenchmark or proof of an intrinsic speed ratio. Cache state, different system prompts/tools, authentication paths, and ordinary API variability remain confounders.

Both produced a three-sentence summary body and distinguished the planned web console. Both violated the no-preamble requirement: Claude Code added an introduction and separator, and Zenloop added an introduction containing extra sentences. The summaries broadly match the architecture, but descriptions of sandboxing should be read as optional functionality, not guaranteed isolation; Zenloop's wording about cycles refers to definition graphs, not cyclic runtime ownership. These compact outputs were not exhaustive correctness checks.

The first Zenloop launch failed at keychain retrieval before any API call. Its logs are preserved with the `initial-keychain-failure-` prefix. The successful run used the exact previously working cached executable from the earlier report comparison, instead of the current `go run` executable; the failure's OS trust/ACL cause was not established. Its 12.44-second duration excludes the failed launch and manual recovery, and includes successful process startup. Because Zenloop was retried after Claude Code finished, the successful pair was not concurrent. This executable/authentication setup issue remains a separate follow-up; it is not hidden in the successful timing.

No SDK/harness runtime code was changed, no full test suite was run, and the reviewed root project report was preserved. Both successful traces confirm no model-requested workspace files were created or changed.

- [Exact setup](../../bin/haiku-three-sentence-20261031-183542/experiment.json)
- [Short-summary metrics](../../bin/haiku-three-sentence-20261031-183542/metrics.json)
- [Claude Code unedited response](../../bin/haiku-three-sentence-20261031-183542/claude-code/summary.original.md)
- [Zenloop unedited response](../../bin/haiku-three-sentence-20261031-183542/zenloop/summary.original.md)
- [Zenloop successful invocation](../../bin/haiku-three-sentence-20261031-183542/zenloop/actual-command.json)
