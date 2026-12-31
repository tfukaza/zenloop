# SDK directory organization

Implemented. The SDK root went from 101 Go files to 62, including a drop
from 52 to 28 root test files. Existing tests and benchmarks are still
discovered across the SDK module. Read the [SDK map](../../sdk/README.md) for the
current entry points and the [integration suites](../../sdk/internal/integration/)
for end-to-end SDK coverage.

The remaining root files describe how an agent is configured, how a session
runs, and how the runtime coordinates agents. The scope is `sdk/`. Code,
examples, and documentation are consumers of these package boundaries.

## How files get a directory

Treat a source and test pair such as `resources.go` and `resources_test.go`,
or a family with a shared prefix such as `checkpoint_*`, as a candidate for a
directory. Check what the files own and which callers use them. Some tests with
the same prefix exercise a whole session and belong with runtime integration
coverage. Go compiles each directory as a package, and `Session` methods must
be defined in the package that declares `Session`. Move a cohesive component
and call it from the session method when the operation can take specific inputs
and return a result. Keep transactions that span admission, tree membership,
and durable publication in `sdk` under their current locks.

Use `internal/` for implementation packages. Reuse an existing owner where
the dependencies allow it. Add a nested package when it owns distinct logic or
test fixtures. Keep the host entry points `sdk.Agent`, `sdk.Session`, and the
documented model, tool, resource, and tracing packages at their current import
paths. Follow the [public API audit](../plans/go-test-organization.md) when an extracted
component uses host-facing types.

## Production layout

| Current files or responsibility | Destination and boundary |
| --- | --- |
| `resources.go` and `managed_paths.go` | `sdk/internal/resources` builds and selectively refreshes the skills and docs mounts from explicit inputs. Use `sdk/internal/workspaceview` for path reservation and scoped filesystem caching. The root's definition code publishes the resulting resource catalog and selects which sources the agent may read. `sdk/resource` continues to own the namespace filesystem. |
| Lifetime and `tracing.go` | Place the lifetime primitive and its tests in `sdk/internal/agentlifetime`. Place per-agent span totals and diagnostic measurements in `sdk/internal/telemetry`, built on `sdk/tracing`. Session code supplies IDs, passes in the context, and decides when to record completion. `lifecycle.go` owns the shutdown order and joins. |
| `transcript.go` | `sdk/internal/transcript` owns file creation, buffered writes, sticky I/O errors, flush, and close. The runtime supplies session and agent IDs, checkpoint-aware mutation records, and the boundaries at which those records are written. Preserve the JSONL format and the existing flush and error semantics. |
| `delivery.go`, `operations.go`, and `messaging.go` | `sdk/internal/delivery` owns message body formatting and byte limits, including the formatting benchmark. Keep queue admission, inbox claims, history commits, acknowledgement, and scheduled wakeup with the session. The existing `sdk/messaging` packages own the broker and message contracts. |
| `provider_mcp.go`, `mcp_attachment.go`, `tool_session.go` | `sdk/internal/providerbinding` owns provider MCP validation and selection and provider tool-session binding by ID. Agent definition preparation selects attachments and publishes the prepared configuration. `sdk/mcp` and `sdk/mcp/catalog` still own MCP connections and catalogs, and the host-facing `sdk.MCPServer` stays in `sdk`. |
| `model_request.go`, `runtime_context.go`, `runtime_catalog.go`, `runtime_events.go`, and `system_notice.go` | Reuse `sdk/internal/prompt` for prompt rendering and `sdk/internal/toolreplay` for provider replay. Name the remaining root files by their job, including request preparation, catalog publication, and live notices. Keep record construction and publication close to the conversation changes that consume them. Fold the small event helpers into the code that produces those events. |
| `history.go`, `context_window.go`, `context_editor.go`, `message_list.go`, and `hibernation.go` | Keep the context view and its public editor in `sdk`. The editor uses the same message representation as checkpoints, hibernation, and replay. Put context reads, edits, and their transaction helpers together, with the ordered list beside the context view. Extract transcript I/O as above. A later public conversation package would require a separate API decision. |
| `checkpoint.go`, `checkpoint_commit.go`, and `checkpoint_restore.go` | Keep the SDK checkpoint contract and the runtime's commit and restore steps together. The commit path decides when changes become visible and the restore path binds definitions, rebuilds history, and registers agents. Keep focused tests on any encoding or validation within the component that owns it. Code journal replay remains in Code. |
| `agent.go`, `agent_tree.go`, `agent_snapshot.go`, `agent_phase.go`, `subagents.go`, `admission.go`, `scheduler.go`, `task.go`, and `turn.go` | Keep the agent definition, tree, and session loop in `sdk`. Combine the small tree and snapshot files around agent lookup and status. Keep child creation and fork setup together. Admission, execution, and teardown stay in their own readable source files. |
| `tool_discovery.go`, `tool_loading.go`, `tool_execution.go`, `builtin_tools.go`, `agent_tool.go`, `reload.go`, `structured_output.go`, and `zz_tools_gen.go` | Keep session-bound adapters beside runtime tool dispatch. Group the small discovery and loading helpers by their shared responsibility. Reuse `sdk/tool` for tool contracts, `sdk/internal/toolschema` for validation, and `sdk/internal/toolreplay` for recorded exposure. Generated adapters follow their tool declarations and the corresponding generator directive. |

Give each extracted owner a short README. It should say what data the package
owns and where to read the runtime call site. Update the [SDK reading map](../../sdk/README.md)
to start at `Session` and point to those directories.

## Test layout

- Keep component tests and their benchmarks beside the component. Split mixed
  files by scenario. For example, resource mount and refresh cases belong in
  `internal/resources`. Reloads during tool execution and per-agent isolation
  belong in the runtime scenarios. Split delivery byte-boundary tests from
  delivery acceptance and acknowledgement tests the same way.
- Group scenarios that use the public SDK under `sdk/internal/integration/`.
  Start with `lifecycle` for startup, child trees, forks, shutdown, and waits;
  `conversation` for messages, scheduling, context editing, persistence, and
  hibernation; and `tools` for resource reload, discovery, MCP, tool execution,
  and structured output. Add an `observability` suite for tracing, callbacks,
  and model observations. Share the scripted model and test setup across suites
  through integration-scoped helpers. Use `testdata/` for fixtures unique to
  each suite.
- Keep SDK-level tests that need private state or injected failures in `sdk`,
  grouped by the runtime invariant they exercise. Tests that import `sdk`
  from a separate test directory cannot use the helpers in `export_test.go`.
  Replace those helpers with public `Start`, `Wait`, `Snapshot`, or history
  observations where those APIs prove the same behavior. Keep cases that need
  an individual run handle or a private failure injection in the owning
  package. Preserve their assertions and keep test hooks out of production.

## Implementation order and completion checks

1. Finish [grouping the session fields](sdk-session-state.md) and the fork
   schema cutover. Capture the root file count and the discovered SDK tests and
   benchmarks with `go test -list . ./sdk/...`.
2. Move resource loading, lifetime, telemetry, transcript I/O, delivery
   formatting, and provider bindings with their focused tests. Move one owner
   at a time and check its new dependency direction. New internal packages
   should compile independently of the root `sdk` package.
3. Move public-API scenarios and their fixtures by feature. Consolidate the
   runtime's remaining source and white-box tests around the owner names above.
   Compare the final root listing with the 100-file baseline and account for
   each test or benchmark by its destination. Aim to bring the root down to
   roughly half its current file count through these moves.
4. Update public Go package references, links to source and tests, and the SDK
   reading map. Verify the normal entry points with
   `go test -race ./... ./sdk/...`, `go vet ./... ./sdk/...`, and
   `go run ./sdk/cmd/zenloop-toolgen -check ./... ./sdk/...`. Preserve existing
   platform constraints and verify the examples and Code builds through those
   checks.
