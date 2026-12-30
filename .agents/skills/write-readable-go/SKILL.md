---
name: write-readable-go
description: Write, refactor, and review Go for readability, minimal specified functionality, clear ownership, and complete API cutovers in ZenLoop. Keep implementations simple and within the requested scope.
---

# Write Readable Go

Optimize for the reader's understanding with explicit data flow and accurate
names. Read relevant repository instructions and the [overview](../../../README.md).
Consult the [session design](../../../docs/public/adk/03-reference/03-runtime/01-session-runtime.md) or
[provider contracts](../../../docs/public/adk/03-reference/02-models/01-provider-models.md) when those areas change.

## Implement only the specified capability

Treat the specification, explicit user instructions, and agreed plan as the
feature boundary. Implement the smallest cohesive solution that meets them.
Necessary validation, cleanup, and synchronization belong to correct implementation;
additional product capabilities need an explicit requirement.

Leave unspecified features unsupported. Do not invent revision systems, metadata,
configuration, extension points, dependencies, or subsystems for possible future
needs. Resolve a missing feature requirement before implementing it; never silently
expand the spec or use new tests and documentation to justify extra functionality.
Preserve existing supported behavior outside an explicitly requested redesign.

For example, reordering messages in the context window does not imply revision
history, revision IDs, undo, or persistence. Add those only when specified.

## Simplify at the source

- Choose the simplest design that satisfies the contract. Minimize special
  cases, mutable state, branching, and indirection; fewer lines alone do not
  mean simpler code.
- Trace failures to the responsible contract or ownership boundary. Fix that
  source and check affected consumers instead of scattering compensating patches.
  Explain when a complete fix exceeds the authorized scope.
- Keep functions at one level of abstraction. Extract helpers when their names
  clarify the caller; keep them near their owner. Split files by responsibility,
  not line counts, and avoid generic utility buckets and helper forests.
- Prefer guard clauses, explicit error checks, and meaningful intermediate values.
  Wrap errors with useful context while preserving identity when callers need it.
- Keep related state in cohesive structs. Use typed values and narrow interfaces
  where they clarify a contract; avoid interfaces for every concrete type.
  Preserve demonstrated performance requirements.
- Share rules when consumers represent the same concept and should change
  together. Similar-looking code alone does not justify an abstraction,
  particularly when provider differences would require confusing modes.

Consider resource cost during ordinary work: avoid obvious redundant allocations,
copies, computation, and I/O without adding machinery. Use
[write-efficient-go](../write-efficient-go/SKILL.md) for performance-sensitive work
and optimization evidence. Keep a simpler design unless added complexity earns
its CPU, elapsed-time, memory, or I/O benefit.

## Document contracts, not steps

Document exported declarations with Go comments beginning with their names.
Explain non-obvious internal contracts without boilerplate on trivial helpers.
Describe ownership, side effects, cancellation, concurrency, units, and nil/zero
semantics when they affect correct use. Keep shared documentation at its
authoritative declaration rather than duplicating interface contracts.

Keep explanatory comment blocks inside function bodies to two consecutive lines.
Move longer rationale to a declaration comment, focused helper, or supporting
documentation without losing invariants or evading the limit with split blocks.
Preserve required Go directives. Use American English and `gofmt` changed Go files.

Choose names that distinguish session, agent, and run lifetimes; native replay
and display text; shared and per-run limits; and token totals and subsets.

## Respect ZenLoop's ownership boundaries

- Keep the core independent of vendor SDKs. Adapters own native translation and
  replay; public options use ZenLoop-owned types configured through Go values.
  Keep the CLI a thin SDK consumer, and avoid configuration loaders without a
  requirement.
- Preserve native reasoning and continuation data as immutable replay state,
  separate from readable summaries. Never silently discard it to recover from
  an error or rebuild it from public projections.
- Make ownership of pointers, maps, slices, and `json.RawMessage` explicit.
  Struct copies are shallow; snapshot caller-owned options and public mutable
  results at their boundaries.
- Distinguish backend lifetime, run cancellation, and wait deadlines. Honor
  contexts rather than replacing them with `context.Background()` to bypass
  cancellation.
- Give goroutines owners, stopping conditions, and completion signals. Join
  owned work and preserve documented result ordering despite concurrent execution.
- Keep lock ownership/order visible and invoke application callbacks outside
  state locks. Preserve snapshot and callback contracts without exposing internals.

## Complete intended API cutovers

Replace superseded designs completely unless compatibility is explicitly required.
Update affected callers, exports, tests, examples, and documentation in the same
change; search consumers before deletion. Remove obsolete compatibility machinery
within scope. Do not add deprecated aliases, forwarding wrappers, dual paths,
legacy switches, or fallbacks for hypothetical external consumers.

When compatibility is required, retain only that surface and identify it in the
handoff. Distinguish obsolete paths from supported provider options, platform
implementations, and legitimate fallbacks. Structural refactoring preserves
behavior outside the requested redesign.

## Required implementation workflow

Use [maintain-tests](../maintain-tests/SKILL.md) for coverage design and validation.
Passing tests alone do not establish sound design. Make cohesive changes within
scope; do not install tools or rewrite unrelated code merely to apply this skill.

Follow this order for behavioral changes. Substantial changes require two
independent subagent reviews: new features, API redesigns, provider protocol
changes, and concurrency or lifecycle changes. Small localized fixes may use
self-review in the same order unless their risk warrants independent review.
Documentation-only and mechanical changes need appropriate checks, not invented
behavioral tests.

1. **Design tests first.** Identify the required behavior, relevant edge and
   failure cases, and existing coverage. Write concrete inputs, expected outcomes,
   assertions, and fixture/synchronization plans. Draft executable tests when the
   API exists; for a new API, provide reviewable test cases or test skeletons.
2. **Review the tests before production coding.** Give the test reviewer the
   requirements and concrete tests without prescribing conclusions. Review the
   assertions and fixtures themselves, not merely a coverage checklist. Check
   independent expectations, plausible bugs that could still pass, missing edges,
   redundant cases, unnecessary setup, organization, and reliable failure cleanup.
   Resolve material findings before starting production implementation.
3. **Implement and validate.** Write the smallest cohesive implementation that
   meets the reviewed contract, then run the relevant tests and required checks.
   For regression fixes, confirm the test exposes the old defect when feasible.
4. **Review the implementation.** Give a separate code reviewer the requirements,
   diff, surrounding code, tests, and validation evidence. Check correctness and
   security as well as clean organization, readability, efficient resource use,
   minimal scope, ownership, documentation, and obsolete API paths. Passing tests
   do not replace this review; added optimization complexity needs measurements.
5. **Resolve and recheck.** Fix material findings and rerun affected checks. Return
   material test changes to the test reviewer, and obtain follow-up code review
   when corrections materially alter reviewed areas. Revisit test design when the
   contract changes; do not weaken tests to accommodate an incorrect implementation.

Report meaningful changes, intentional contract changes, validation, required
review outcomes, and unresolved limitations. If required delegation is unavailable,
disclose the missing reviews; self-review does not satisfy them.

For key agent-facing design choices, use [design-agentic-tests](../design-agentic-tests/SKILL.md) to define controlled success, cost, token, and latency evidence. Routine refactors do not require live experiments.
