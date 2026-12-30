# One-task SWE-bench development pilot

This experiment gives ZenLoop Code its first historical coding task, followed by
Pi and Claude Code on the **same task**. It is a development pilot, not a
representative benchmark score. The existing [resource benchmark](../bench/)
continues to measure harness overhead independently.

The task is **`pallets__flask-4045`**, rejecting dots in Flask blueprint names,
from [SWE-bench Lite](https://huggingface.co/datasets/SWE-bench/SWE-bench_Lite).
Its historical base commit is
`d8c37f43724cd9fb0870f77877b7c4c7e38a19e0`.

All three use `claude-sonnet-4-5-20250929`, an 8,192-token maximum response,
thinking off, and a ten-minute execution budget. Each retains its own coding
system prompt and native file/shell tools. Skills, extensions, MCP, subagents,
web tools, personal settings, automatic retries, and compaction are disabled
where configured. Native transport behavior and prompt caching can still differ.

Pi is pinned to 1.4.0 and Claude Code to 2.1.316. ZenLoop is compiled from the
current checkout and its binary hash/build metadata are recorded. The official
evaluator and task definitions are pinned to the revisions in `environment.py`;
the npm dependency graph is locked independently of `bench`.

## Prepare and qualify

Requirements: macOS Docker Desktop or a local Linux Docker Engine, Go as specified
by the repository, Git, Python 3.9+ for the runner, and an installed Python 3.10+
for the isolated official evaluator. Preparation downloads public dependencies
and images. It requires at least **12 GiB free** before starting; this conservative
preflight is not a guarantee about total Docker storage. No RAM/CPU caps are set.
Remote Docker daemons and Windows are not qualified.

From the ZenLoop repository root:

```sh
python3 experiments/swebench/run.py prepare \
  --state bin/swebench/setup-pilot-001

python3 experiments/swebench/run.py qualify \
  --state bin/swebench/setup-pilot-001 \
  --output bin/swebench/qualification-pilot-001
```

Every state and output directory must be new. Failed preparation leaves
`setup.json` with a failed/blocked status; use a fresh directory after resolving
the problem. Nothing prunes Docker images, caches, or unrelated resources.

Preparation resolves registry digests and freezes a Linux AMD64 solver image
containing all three harness runtimes and the task's original Python environment.
The source tree must match the selected base commit. Its original Git database
is replaced by a single baseline commit so later fixes cannot be recovered from
future history. The agent runs as the host's unprivileged UID/GID, with dropped
capabilities, no-new-privileges, and writable repository contents.

Qualification first exercises the actual image binaries, including AMD64
compatibility. On an ARM Mac, this uses emulation: native Linux performance is
not implied. Some x64 native binaries require CPU instructions unavailable to
an emulator; a failed version check blocks live execution.

Then qualification runs:

1. The unchanged implementation with the official grading tests. The expected
   regression tests must actually fail; existing required tests must be maintained.
2. The official reference patch. All required regression and existing tests
   must satisfy the official evaluator.
3. A scripted Anthropic endpoint against each real CLI. It requests a read,
   targeted edit, real Python unittest invocation, and completion, checking
   actual tool feedback, the changed file, and every request's model/settings.

The reference solution, grading tests, evaluator files, and credentials are never
mounted into a solver container. Its installed repository tests remain available.

## Run the pilot

Supply `ANTHROPIC_API_KEY` through your shell or CI secret environment. Do not
paste it into a prompt or a command argument. Preparation and qualification do
not require a real key.

```sh
ZENLOOP_LIVE_TESTS=1 python3 experiments/swebench/run.py compare \
  --state bin/swebench/setup-pilot-001 \
  --qualification bin/swebench/qualification-pilot-001/qualification.json \
  --output bin/swebench/pilot-001
```

The default is exactly **ZenLoop → Pi → Claude Code**, once each, sequentially.
All receive identical issue text and task instructions in a fresh container and
session. They cannot see another attempt's files or grading feedback. Model
calls spend Anthropic API credits; the runner enforces time rather than a dollar
budget. An exhausted budget, provider error, unresolved issue, and environment
failure are distinct evidence, not reasons for an automatic retry.

For ZenLoop debugging, select it explicitly:

```sh
python3 experiments/swebench/run.py qualify \
  --state bin/swebench/setup-pilot-001 --harness zenloop \
  --output bin/swebench/zenloop-qualification-001

ZENLOOP_LIVE_TESTS=1 python3 experiments/swebench/run.py compare \
  --state bin/swebench/setup-pilot-001 \
  --qualification bin/swebench/zenloop-qualification-001/qualification.json \
  --harness zenloop --output bin/swebench/zenloop-diagnostic-001
```

Keep each failed attempt. If a harness bug is found, fix it and add a regression
test, prepare/qualify the new frozen build, and use a fresh diagnostic output.
Development retries are not replacements for the initial result. Broader tasks,
repeated trials, and headline comparisons come after this pilot is reliable.
Qualification records exactly which harnesses passed. A ZenLoop-only proof cannot
enable a Pi or Claude Code attempt. Selecting a harness still requires the full
historical baseline/reference checks.

## Grading and evidence

The host collects the workspace before and after the solver. It constructs the
patch using a private bare Git database, without trusting the agent's Git index,
configuration, hooks, or filters. Added, deleted, executable, binary, and symlink
changes are represented. Generated ZenLoop configuration is excluded. Candidate
patches are applied in fresh official evaluation containers; the official test
patch restores its grading tests independently of changes the agent made.
The host evaluator's automatic `.env` loading is disabled before importing
SWE-bench, in addition to sanitizing its process environment. That flag is not
passed into the containers, so Flask's own dotenv tests retain their behavior.

Inspect:

- `run.json` and `REPORT.md`: ordered attempt outcomes, model, frozen binary,
  execution times and reported model/tool calls. A finished experiment may
  legitimately contain unresolved or failed attempts.
- `<harness>/solver/`: exact prompt, native stdout/stderr, transcript/session
  files under `artifacts/`, execution and container identity, and cleanup status.
- `<harness>/patch.diff` and `evaluation/`: the candidate, independent official
  test logs, observed test cases, and resolved/unresolved/error grade.
- `<harness>/requests.jsonl`: request hashes, requested/returned model IDs,
  generation settings, HTTP outcome, and provider token/cache usage. Headers,
  credentials and full request bodies are not stored by this observer.
- `<harness>/predictions.jsonl`: a standard SWE-bench prediction file for that
  harness. Submit these separately: the official evaluator indexes by instance
  ID, so combining different harnesses for the same issue would overwrite entries.

For live model verification, the test runner starts a host-side native HTTP relay
and points each CLI at it. It forwards the workload's own credential and body to
`https://api.anthropic.com`, with ordinary certificate verification and no retries
or credential injection. Every generation request must select the pinned model,
output limit, and thinking setting; complete responses must identify that model.
Pending requests, incomplete streams, and absent identity cannot qualify a run.
This observes traffic through the configured endpoint, not arbitrary networking
performed by generated code.

This is **tier 2**, not a credential-isolating proxy deployment: the API key is in
the workload environment and reaches the measurement relay. File/shell tools and
Docker administrators may access it. The container-to-host diagnostic connection
is HTTP. Do not expose this relay to an untrusted network. Raw CLI output and
transcripts can contain tool-accessible secrets; artifact directories are private
and should be inspected before sharing. No general redaction guarantee is made.

Solver cleanup uses exact recorded container IDs on ordinary exit, timeout, or
interruption. Forced host termination may prevent cleanup; inspect the retained
`container.json` and remove only that container. Grading uses separate unique
run IDs to prevent cached results from being reused. Never interpret process
exit zero alone as a passing coding task.

## Development checks and qualification status

```sh
python3 -m unittest discover -s experiments/swebench -p 'test_*.py' -v
```

Ordinary tests need no Docker, keys, evaluator installation, or vendor calls.
They cover lifecycle failures, evidence validation, response auditing, grading
classification, and trusted patch extraction. `qualify` explicitly performs the
larger real-Docker checks.

Actual host-native scripted checks passed for ZenLoop, Pi 1.4.0 and Claude Code
2.1.316: each performed four model rounds and three real tool calls, edited the
file correctly, and ran the Python test successfully. Evidence is retained locally
at `bin/swebench/native-64e94741/`. These results qualify CLI wiring only; they do
not establish historical-container compatibility or real-model coding quality.

Actual AMD64 Docker qualification passed for **ZenLoop and Pi** in
`bin/swebench/qualification-pilot-002/`: both scripted coding workflows passed;
the unchanged Flask implementation failed both expected regressions while
preserving all 50 required existing tests, and the reference patch resolved it.
The frozen image is recorded in `bin/swebench/setup-pilot-003/setup.json`.
This qualifies the **official required subset**, not a clean full test suite:
the reference run still observed 116 failing and 11 erroring tests outside that
subset, including unrelated dependency deprecation failures. These known baseline
problems distracted both agents. A broader benchmark should use cleaner task
environments; they are not silently counted as agent regressions here.

Claude Code 2.1.316's Linux x64 Bun runtime aborts before `--version` under this
host's QEMU emulator (`MemoryExhaustion`, exit 134, about 50 MiB reported peak
RSS). No container memory cap was configured. This is an environment limitation,
not an issue-solving failure. Diagnostics are in
`bin/swebench/claude-amd64-diagnostic-001/`; the failed three-harness qualification
is retained in `bin/swebench/qualification-pilot-001/`. No version substitution
or emulator workaround is applied to the comparison.

Two earlier image-build attempts failed the exact-tree check; reconstruction
initially lost tracked-but-ignored Flask `.env` test fixtures. The Dockerfile now
restores archive modes, force-adds the exact original tracked-file list, and
checks tree equality before exposing the checkout. Both failed setup states
(`setup-pilot-001` and `setup-pilot-002`) and their build logs are retained.

## First paid pilot

One attempt each, same Sonnet snapshot and prompt, with the key supplied from
the host's `.env` `CLAUDE_API_KEY` assignment to the workload's
`ANTHROPIC_API_KEY` environment variable. The runner itself requires an explicit
environment credential and does not auto-load `.env`.

| Harness | Execution | Seconds | Model calls | Tool calls | Official result |
|---|---|---:|---:|---:|---|
| ZenLoop | Completed | 366.872 | 65 | 64 | Unresolved: 1/2 regressions pass, 50/50 required existing tests maintained |
| Pi 1.4.0 | Completed | 527.576 | 99 | 98 | Unresolved: the same 1/2 regressions pass, 50/50 maintained |
| Claude Code 2.1.316 | Not run | N/A | N/A | N/A | Native runtime abort under AMD64 emulation |

Both patches reject dotted blueprint names but leave dotted endpoint validation
raising `AssertionError`; the second official regression expects `ValueError`.
Both executions finished within the common budget with verified model/settings.
No ZenLoop tool-loop crash occurred. Neither patch is labeled resolved.

ZenLoop used **3,825,880 uncached input tokens** and no prompt-cache tokens.
Pi used 583 uncached input, 61,575 cache-write and 3,168,558 cache-read tokens.
Output was 18,151 tokens for ZenLoop and 25,785 for Pi. These are audited provider
counters, not a billing estimate. The pilot exposed missing default Claude
cache opt-in, since fixed and [qualified separately](../../sdk/provider/README.md#prompt-caching).
The frozen pilot image and its results remain unchanged. Both agents also
over-verified and added unnecessary files. Do not infer
overall coding quality or harness superiority from this one task.

The actual report and unedited evidence are in `bin/swebench/pilot-001/`:
`REPORT.md`, `run.json`, and each harness's patch, transcripts, API audit, and
independent evaluation logs. Initial failures and startup diagnostics remain
separate. No paid rerun replaced either outcome.

Reference: [official SWE-bench evaluation guide](https://www.swebench.com/SWE-bench/guides/evaluation/).

## Second pilot: Django resolver caching

The runner also supports the pinned SWE-bench Verified task
`django__django-11333`, at commit
`55b68de643b5c2d5f0a8ea7587ab3b2966021ccc`. Its issue concerns duplicate
URL resolver caches when the default URL configuration is resolved at different
call sites. This is an approachable development task, not a representative sample.

```sh
python3 experiments/swebench/run.py prepare \
  --task django__django-11333 --state bin/swebench/setup-django-001
python3 experiments/swebench/run.py qualify \
  --state bin/swebench/setup-django-001 \
  --output bin/swebench/qualification-django-001
ZENLOOP_LIVE_TESTS=1 python3 experiments/swebench/run.py compare \
  --state bin/swebench/setup-django-001 \
  --qualification bin/swebench/qualification-django-001/qualification.json \
  --output bin/swebench/django-pilot-001
```

Only preparation takes `--task`; qualification and comparison use the task frozen
in the prepared state. Omitting it retains the original Flask pilot.

On this Apple Silicon host, enabling Docker Desktop's Rosetta emulation fixed
Claude Code 2.1.316's QEMU startup crash. Its full scripted container workflow
passed in `bin/swebench/qualification-claude-rosetta-001/`. Earlier failures remain
valid records of the QEMU environment. All three harnesses must be requalified
in each newly built solver image before comparison.

### Qualified Django pilot result

All three first attempts resolved the task under official grading, with matching
model/settings audits. Evidence is in `bin/swebench/django-pilot-001/REPORT.md`
and the per-harness transcripts, patches, API audits, and evaluation logs.

| Harness | Coding seconds | Model calls | Tool calls | Official result |
|---|---:|---:|---:|---|
| ZenLoop | 316.581 | 65 | 64 | Resolved |
| Pi | 422.686 | 80 | 79 | Resolved |
| Claude Code | 361.538 | 59 | 58 | Resolved |

All used `claude-sonnet-4-5-20250929` and prompt caching. One task and one attempt
per harness demonstrate working execution, not a general quality ranking.
Execution seconds exclude runner preparation, patch collection, and evaluation.

The first Django qualification failed because the benchmark generated ZenLoop's
old flat config format. The adapter now writes `session.credentials` and
`defaults` in the current format; all 53 offline tests pass. Qualification
`qualification-django-002` passed all three scripted workflows and the baseline
and reference checks. The failed first qualification is retained.

Patch extraction also exposed substantial runner overhead on Django: it launches
Git once per file while building trusted snapshots. That is a future runner
optimization; it did not consume any agent's execution budget or alter grading.

## Measured coding trials

Measured trials report harness-process and complete-container usage separately.
Harness counters include in-process tools; shell commands and test processes are
external descendants. Container totals include all of these and collector overhead.
Memory averages are time-weighted; process RSS and execution-window container
peaks are sampled every 100 ms, so short peaks may be missed. The kernel's
container-lifetime peak is a different metric and includes setup. CPU utilization
uses 100% for one fully occupied core. Missing counters are unavailable, not zero.

CPU and memory are required by qualification before a measured paid run. Retained
resource samples accompany summaries, including failures and timeouts. File I/O
character counts include pipes and other non-file traffic; storage counters reflect
storage accounting and may differ from application bytes because of caching.
LLM audit bytes count HTTP bodies, not TLS wire bytes or exact per-process network
usage. Container network totals also include non-LLM traffic.

Official benchmark grading may restore benchmark-owned test files. Candidate
validation is therefore reported separately and runs the complete submitted patch
with its own test edits in a fresh, credential-free, network-disabled container.
For the Django pilot it runs the `urlpatterns` suite through Django's test runner.
A failed candidate check never silently changes an official grade to passing.
Unicode output is qualified under the historical Python interpreter with an
explicit UTF-8 environment. Nonzero tool commands remain model-visible feedback;
they are not automatically retried or treated as SDK crashes.

Patch collection uses a private bare Git repository and batched fast-import,
without executing solver Git metadata or repository filters. Preparation, patch
collection, candidate validation, and grading remain outside coding execution time.

### First measured trial

The final collector-qualified image is in `setup-measured-django-003`, with proof
in `qualification-measured-django-003`. All three scripted harness workflows and
required RAM/CPU telemetry passed. The measured paid trial `django-measured-001`
was stopped after Anthropic rejected calls for insufficient credits. Retained
partial telemetry must not be interpreted as a completed resource comparison.
Process file-I/O counters were unavailable in this Rosetta workload and remain
null; container storage and network counters were retained. The original complete
unmeasured Django pilot remains the correctness comparison. Repeat in a new output
directory after credits are replenished.

### Completed measured trial

`django-measured-002` completed after credits were replenished. All three harnesses
passed official grading, complete candidate `urlpatterns` validation, model/settings
audits, and resource collection. The same frozen image and qualification were used.

| Harness | Coding seconds | Average harness RSS MiB | Sampled peak RSS MiB | Sampled harness CPU seconds | Container CPU seconds |
|---|---:|---:|---:|---:|---:|
| ZenLoop | 287.688 | 62.345 | 62.777 | 0.670 | 68.711 |
| Pi | 350.996 | 166.488 | 172.469 | 12.100 | 127.700 |
| Claude Code | 352.996 | 296.122 | 328.293 | 12.320 | 40.670 |

The full report includes container memory, storage I/O, and network counters.
No missed sampling ticks, container OOM events, or sampled swap use were recorded.
Collector CPU overhead was 6.34/7.42/7.67 seconds respectively and is included in
container totals. One historical task is not a general performance ranking; tools
and test workloads differ. RSS and cgroup memory are distinct accounting measures
and should not be subtracted to infer tool memory. Resource measurements are under
Docker Desktop's Linux VM and Rosetta, not native Linux hardware.
