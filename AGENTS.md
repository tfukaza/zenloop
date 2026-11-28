# Repository instructions

Zenloop is in early development. Every change that replaces an existing design
MUST make a clean, breaking cutover to the new design. Remove the superseded
implementation and update all affected callers, tests, examples, and
documentation in the same change. Do not add compatibility aliases, adapters,
fallback paths, or migrations for superseded designs.

## Milestone codebase review

After every major milestone, use the [untangle-codebase skill](https://github.com/caldoai/skills/blob/main/skills/untangle-codebase/SKILL.md) to review the codebase before calling the milestone complete.
Look for hidden coupling, unnecessary dependencies, duplication, dead code, and
special cases introduced or exposed by the milestone. Simplify the design while
preserving intended behavior. Apply the clean-cutover rule to any design the
review replaces, then run the relevant checks and report what changed.
