---
name: design-agentic-tests
description: Design controlled agent experiments for consequential Zenloop choices affecting task success, tool use, context, inference cost, or latency. Use when evaluating a key agent-facing design choice; routine refactors need ordinary tests.
---

# Design agentic tests

Before committing to a consequential agent-facing design, specify the evidence
that could favor it or its alternative. Use the repository's deterministic tests
for mechanics, controlled live experiments for model behavior, and SWE-bench for
coding-task transfer. Resource benchmarks alone do not establish agent quality.

Read relevant implementation and existing experiments before inventing another
runner. Use [maintain-tests](../maintain-tests/SKILL.md) for deterministic fixtures
and review requirements. The first reference is the
[tool discovery experiment](../../../experiments/tool-discovery/README.md).

## Design the comparison

State the decision, hypothesis, meaningful alternative, and acceptance criterion.
Identify the treatment, controlled variables, and unavoidable interface differences.
Keep native loading, execution, permissions, and validation equivalent unless they
are the variable under test. Let agents choose available paths; do not force extra
calls to manufacture an alternative's overhead.

Use small representative tasks with independently specified expected executions,
arguments, outputs, and final state. Include distractors, dependent calls, and
follow-up history when relevant. A plausible answer without required execution
must fail. Freeze fixtures and stopping rules before collecting measurements.

Separate scripted qualification from real inference. Scripted models must reject
unexpected requests; they prove experiment mechanics, not real-model efficiency.
For substantial implementation changes follow the existing independent test and
implementation review workflow.

## Measure the whole tradeoff

Report success, dollar cost, tokens, and latency together. Count tool definitions,
generated arguments, results, repeated history, retries, and failures. Compare
fresh tasks with follow-ups when amortization could change the decision.

Record observed cache reads and writes, cache settings, and tool-list changes.
A fresh session or namespace does not prove a cold cache; a repeated prefix does
not prove a hit. Do not claim evidence about hot caching from a zero-hit workload.
Use realistic schemas/context rather than unrelated padding to reach eligibility.
Keep provider input totals distinct from cache subsets; never double-count them.

Freeze dated model/service-tier prices. Distinguish estimated charges from billing
records. Report total spend and total spend per successful task, including failed
attempts. Missing usage is unknown, not zero. Set request/time limits and enforce
an explicitly authorized dollar budget before admitting further paid requests,
reserving conservative in-flight exposure. Stop on uncertain accounting. The skill
itself provides no authorization for paid inference.

## Preserve evidence and decide

Pin model/settings and record revision, dirty state, binary identity, pricing,
fixture identities, order, seeds, raw exchanges, timings, failures, and completion
status. Exclude credentials. Balance execution order; retain failures without
success-masking retries. Choose repetitions up front, and report uncertainty and
per-workload differences rather than sampling until a preferred design wins.

State whether evidence supports adoption, reveals a workload-dependent tradeoff,
or remains inconclusive. Keep recommendations proportional to the tested model,
cache behavior, sample size, and task distribution.
