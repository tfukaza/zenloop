---
layout: ../../layouts/Docs.astro
title: "Deployment local"
---

# Deployment local


## Local Code demo with keychain credentials

This is phase 1 of the [deployment roadmap](https://github.com/tfukaza/zenloop/blob/main/docs/deployment-demos.md). It uses the real
Code CLI to inspect a tiny repository and return a Markdown report. The runner
copies the fixture into a fresh artifact directory; it never modifies the source
fixture or the existing executable, and never stores, deletes, or authorizes keys.

```text
Demo runner → Code CLI → Anthropic
                 ↑
             OS keychain
                 |
         read / glob / search → copied Stock repository
```

The CLI resolves the key through the OS keychain for requests. Configuration
contains only `credentials.anthropic.source: keychain`, so an environment key
cannot override it. The provider key is available to the process making the
request; this is not proxy-based secret isolation.

## Prerequisites

Use Go 1.26+, Python 3.9+ (standard library only), an Anthropic API account,
an explicit model ID available to that account, and an unlocked supported OS
keychain. See [credential setup](/docs/harness/deployment/) for macOS/Linux requirements.

On macOS, reuse your existing signed binary, or build with your persistent signing
identity. Do not replace an already authorized binary with `go run` or an ad-hoc
build and expect its keychain access to survive.

```sh
## macOS; requires an existing persistent code-signing identity:
export ZENLOOP_SIGN_IDENTITY='YOUR_EXISTING_SIGNING_IDENTITY'
sh scripts/build-macos.sh -tags zenloop_anthropic

## Linux alternative; requires a running Secret Service and session D-Bus:
## go build -tags zenloop_anthropic -o bin/zlc ./code/cli
```

If no Anthropic key is stored, use `bin/zlc auth login anthropic` once. If an
existing entry needs approval for this executable, run:

```sh
bin/zlc auth authorize anthropic
```

Neither command makes an inference request. Do not paste keys into configuration,
command-line arguments, prompts, or reports.

## Run the paid demo

Run from the Zenloop repository root. Choose a new output directory each time.

```sh
export ZENLOOP_MODEL='YOUR_ANTHROPIC_MODEL_ID'
ZENLOOP_LIVE_TESTS=1 python3 scripts/repository_demo.py \
  --zlc bin/zlc --model "$ZENLOOP_MODEL" \
  --output bin/deployment-local/run-001
```

The runner first inspects credential metadata. `present` does not prove read
access or provider authentication; only a successful live request establishes
those. It then invokes `zlc --json --verbose` with the prompt on stdin.
The generated `.zenloop/config.yaml` selects only `read`, `glob`, and `search`, with
empty skill/subagent lists and compaction disabled for this small task. Budgets:
at most six model calls, 1,200 output tokens per response, 45 seconds per model
request, and a 180-second overall runner timeout. These are demo budgets, not SDK
RAM limits or a guaranteed dollar cap.

The prompt requests a brief explanation of Stock, its implementation and tests,
file citations, and two inventory calculations. The model returns the report;
the runner saves it without granting a file-writing tool.

Local read tools retain the host process's filesystem permissions and accept
absolute paths. This trusted-fixture demo is **not a filesystem sandbox**.
The validator rejects successful reads outside the fixture after execution;
this check does not prevent such reads. Later phases qualify containment.

## Inspect the evidence

| Artifact | Meaning |
|---|---|
| `workspace/` | Fixture copy and generated agent configuration |
| `prompt.txt` | Exact user input |
| `run.json` | Model, platform, credential source, executable SHA-256 |
| `auth-status.json` | Source and entry metadata, without key values |
| `result.json` | CLI task result and usage counters |
| `stderr.log` | Model/tool activity and errors |
| `transcripts/` | Actual tool calls, results, and final answer |
| `validation.json` | Pass/fail, checks, counts, and elapsed time |
| `report.md` | Validated final answer, created only on success |

Validation checks complete read coverage of README.md, stock.go, and
stock_test.go, exact numbered read contents, call/result identities and counts,
an unchanged repository, successful completion, final transcript agreement, file
references, and the two known calculations. Recoverable tool errors are reported;
they do not fail a run that subsequently produces complete correct evidence.
This is a mechanical correctness check, not a general factual-quality grader.
Read the prose yourself as part of the demo review.

Artifacts live in a private directory. The runner does not dump environment
variables or HTTP headers, but transcripts and provider diagnostics are raw
execution evidence, not a universal secret-redaction system. Inspect them before
sharing. Remove the chosen run directory when finished; this does not delete any
keychain entries.

## Repeatable tests without keys or paid APIs

```sh
python3 -m unittest discover -s scripts -p 'test_repository_demo.py' -v
go -C examples/deployment/repository test ./...
```

To retain a deterministic sample report and its evidence, supply a fresh directory:

```sh
ZENLOOP_DEMO_TEST_OUTPUT="$PWD/bin/deployment-local/deterministic-001" \
  python3 -m unittest discover -s scripts -p 'test_repository_demo.py' -v
```

This artifact is labeled `deterministic-native-http`; its prose comes from the
fixture server. It is useful for inspecting the harness evidence, not assessing
an LLM's ability to summarize a repository.

The tests build a temporary real Code CLI and run it against a local scripted
Anthropic HTTP server with a synthetic environment key. The server checks the
native request, tool catalog, and actual file results before returning a report.
The same report validator is exercised against both valid and corrupted evidence.
Additional tests check the live-run gate and retained failure artifacts.

**This deterministic test does not test the personal keychain or real inference.**
Native credential tests remain in `sdk/credential`. No live run is claimed until
the opt-in command succeeds and its artifacts are inspected.

## Failures

- Missing or denied keychain access: inspect auth metadata and diagnostics, then
  use the existing credential setup/authorization instructions. There is no
  environment fallback.
- Provider rejection, timeout, or exhausted model-call budget: inspect the task
  result and stderr. Failed runs retain their evidence and exit nonzero.
- Incorrect or unsupported report: inspect validation.json and the transcript.
  Keep failed attempts separately rather than retrying until a favorable result
  conceals the failure.
- Output already exists: use a different directory. Existing artifacts are never
  overwritten by the runner.

Ctrl-C interrupts the run. A hard interruption may leave partial artifacts;
absence of a passed validation result must never be treated as success.

