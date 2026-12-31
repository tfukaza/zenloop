# Repository instructions

ZenLoop is a greenfield project. Backward compatibility is out of scope across
APIs, configuration, protocols, and persisted state. Every change that replaces
an existing design MUST make a clean, breaking cutover. Remove the superseded
implementation and update all affected callers, tests, examples, and
documentation in the same change. Do not add compatibility aliases, adapters,
fallback paths, or migrations for superseded designs.
