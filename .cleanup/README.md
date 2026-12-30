# SDK architecture cleanup

## Ownership decisions

- ZenLoop Code owns the declarative agent recipe schema in `code/recipe`. The SDK owns bound definitions, runtime patches, and the standalone workflow runner.
- Queued user input uses `sdk.UserMessage`. Tasks and background tools share `work.Status`. Task checkpoint status lives in `Info.Status`.
- The optional MCP transport produces `mcp/catalog.Server` without importing the agent runtime. Agent attachment policy remains in the SDK. Discovery decodes schema objects once and preserves exact metadata and local schema references.
- The runtime determines which catalog facts context managers protect. Compaction owns retention, summarization, and reuse of a successful reset while the retained messages stay the same. The model request owns prefix comparison for token measurement.
- Per-turn deferred-tool views filter retained loads without changing them. Baseline updates reconcile retained loads. Portable loading requires an enabled, matching baseline registration.
- Workflow program validation and runtime normalization share input-name validation. Checkpoint writes and observer snapshots share lifecycle status calculation.

## Follow-up boundaries

Keep root and child session lifecycle design together for a dedicated API review. The Code binder still accepts flat MCP catalogs from container and custom integrations. A change to its catalog interface should cover those callers together.

## Verification

The milestone review checked dependency direction, removed API references, checkpoint status, turn-only tool selection, request prefix semantics, and schema references. Verified with `go test -race ./sdk/... ./...`, `go vet ./sdk/... ./...`, the MCP-tagged CLI and worker tests, and the standalone stdio example. The dependency check asserts that the MCP transport excludes the root runtime. The crash test keeps worker stdin open through process exit so EOF cannot start graceful shutdown during the simulated crash.

## Tool, MCP, and skill follow-up

- Registered tools use a business binding for explicit host calls and worker contracts. MCP model-choice calls use the same nested envelope in-process and through a Code worker, including after policy updates.
- Code and its worker manifest consume server-keyed MCP catalogs. Resource and prompt helpers follow the server's advertised capabilities. The SDK validates shared helper contracts and owns routing.
- The sandbox reuses its resolved registry for invocation. The SDK also resolves custom bridge calls against the agent registration after checking bridge membership and permissions.
- Compiled skills share normal tool description and foreground execution rules. Dispatch preserves the outer call in hooks and carries the resolved target for traces. Scheduling belongs to the selected script.
- Skill resource mounting, workspace policy, and worker handoff share one disk source directory rule. Resource mounts publish complete membership, and only a missing root triggers lazy disk skill registration.

Regression coverage includes model-choice MCP business arguments through host admission, capability-aware MCP catalog construction, and atomic resource mount failure.

The MCP-tagged repository suite, affected race tests, dependency checks, vet, and the standalone stdio example passed. Docker qualification was unavailable because the daemon was unreachable and no qualification image was configured.
