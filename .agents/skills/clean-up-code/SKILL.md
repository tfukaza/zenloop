---
name: clean-up-code
description: Review and simplify code architecture through a module map and focused subagent reviews. Use for structural cleanup or milestone refactoring.
---

# Clean up code

## Principles

- Give each responsibility one owning module. Define its public interfaces, data schemas, and behavioral contracts. Make dependencies and required call order explicit.
- Configuration describes what the program does. Implementation determines how. Avoid one-off flags. Review the entire relevant configuration or API surface whenever you add or change any part of it.
- Keep one canonical path per operation and one implementation per rule. Remove redundant wrappers and dead code. Use descriptive names and consistent conventions.
- Give each function one job. Document its contract, prefer pure functions, and document any side effects.
- Replace superseded designs with a clean cutover. Add compatibility paths or adapters only when the spec explicitly requires legacy support and repository rules permit it.

## Workflow

1. Read existing `.cleanup/` notes first. Preserve prior decisions unless current requirements or code evidence justify changing them. Record why any decision changes.
2. **Pass 1.** Map the key modules and their dependencies in a temporary architecture document. For each, describe its current and intended responsibility, interfaces, schemas, and contracts. Flag overlapping ownership and hidden coupling.
3. **Pass 2.** Assign one review-only subagent per module. Give each the architecture document and module paths. Each agent inspects only its assigned module and writes a temporary report with file references, findings against the principles, and proposed fixes. Run agents in batches as needed.
4. Consolidate the reports, resolve cross-module tradeoffs, and apply the fixes. Update affected callers, tests, examples, and docs. Preserve required behavior and run the relevant checks.
5. Update a single `.cleanup/README.md` with what changed, why, and how it was verified. Carry forward decisions that still apply and remove the temporary architecture document and reports.
