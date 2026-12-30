# Per-agent capability discovery and access

Status: Phases 1 and 2 implemented. Review each remaining phase before implementing it.

## Design

Registration makes a definition available to the host. Assignment makes it visible and usable by a particular agent, subject to host policy. Activation makes an assigned deferred tool callable by the model or an assigned deferred subagent spawnable. An agent's prompt, discovery results, and access checks use these same states.

The file policy covers ZenLoop's model-facing built-in file tools, including when they run through the tool bridge. Shell commands, custom host tools, and OS-level isolation remain deployment responsibilities. Code Server's separately granted `list_agents` tool remains a project messaging directory for live agents and inboxes.

## Phase 1 · Honor explicit skill assignments

### Assignment contract

| Entry point | Skill registration and assignment |
| --- | --- |
| Code YAML | Discover disk definitions for the host catalog and combine them with host-supplied definitions. Resolve `defaults.skills`, the root or child override, and any host root override through the existing inheritance rules. An omitted list inherits. An empty list clears. The built-in default is empty. A named child inherits from the baseline independently of the root. |
| Code Go | Bind the same lists against the definitions supplied in `code.Config.Skills` and `code.Bindings.Skills`. Binding performs no disk discovery. Host-supplied disk and compiled definitions follow the same assignment rules. |
| Standalone SDK | Treat each recipe's `Agent.Skills` as its explicit registrations. An entry is selected by default subject to that recipe's capability overrides, agent policy, and the session ceiling. Each child recipe supplies its own list. An empty recipe starts with no skills. |

In Code, retain registered definitions in the trusted recipe so host APIs can inspect and explicitly select them later. The resolved list determines the startup selection. A false skill capability override can disable a listed entry. Reject a true override outside the resolved list and reject unknown names. Apply the existing policy rules to selected entries, including the session ceiling. A policy allowlist alone grants no assignments. Check the root and named child lists with the same validation.

Use the same effective set for `skills://`, `load_skill`, and the catalog-backed `run_skill_script`. Preserve the existing prompt format: compiled skills contribute names and descriptions, disk skills are discoverable via the URI, and instructions load on demand. Build prompt guidance from actual tool and resource availability so it never suggests a denied loader. Keep the script dispatcher opt-in and scoped to effective skills that define compiled scripts. When the loader is available, looking up an unassigned name returns the same error as looking up an unknown name.

### Refresh and updates

| Operation | Effect |
| --- | --- |
| `ReloadSkills` / `reload_skills` | Rebuild the invoking agent's skill resource index from effective definitions at their registered paths. Keep recipe metadata, compiled registrations, and selection state. Files under an assigned mount can appear on refresh. A new sibling skill directory grants no access. Disk contents retain their existing live-read behavior. |
| `Reload` / `reload` | Refresh resources and apply the trusted callback's update if one exists. Code YAML rescans registered definitions, rebinds the invoking agent's config, and can publish new assignments and frontmatter metadata. An explicit replacement skill list in the callback is authoritative, including an empty list. Code retains host registrations through its binder and resolves their assignments from configuration. |
| Host SDK update | Replace registrations through `AgentUpdate.Skills` or change selections among registered entries through `AgentUpdate.Capabilities.Skills`. Apply the existing policy ceiling before publication. |
| Host Code update | `ApplyAgentConfig` can replace the selection by name among the agent's registered definitions. An explicit list clears omitted names. With a list, reject a true override outside that list. A capability-only host patch can explicitly select a registered name within policy. |

Publish the new definition, tool bindings, and resource index together at the existing operation boundary. A failure to bind or mount leaves the previous definition and index active. External edits to live disk files can still affect reads through the previous index. Keep detailed reload diagnostics on the host operation handle. Model-visible reload failures use a generic notice so trusted discovery errors cannot disclose unrelated filenames or registrations. A successful catalog notice names only effective additions, changes, or removals.

Reload affects only the invoking agent. A replacement child recipe applies to future spawns. Existing children keep their own assignments until they update or reload. Checkpoint restoration mounts the resolved recipe using its saved bindings and current policy.

### Implementation order

1. **Bind and validate Code selections.** Update the skill loop in [Code bindings](../../code/config.go) to derive selections from the resolved list, overrides, and policy. Keep the host catalog and sorted registration order. Use the same selection checks for startup and explicit lists in the session setup in that file. Continue using the YAML adapter to discover registrations and bind reloads. Apply a queued replacement list against the registrations present when the operation commits.
2. **Remove implicit SDK discovery.** Delete the discovery and merge helpers in [sdk/resources.go](../../sdk/resources.go) and their callers in root startup, subagent updates, and reload. Mount prepared definitions for root startup, host and model spawns, and checkpoint restoration. Each runtime instance gets its own resource view. Attach mounts to an instance-owned definition so spawning from a shared prepared child recipe cannot mutate a sibling's view. Keep explicit discovery through `skill.Discover` and the YAML adapter. Remove `SessionConfig.SkillRoot` and its automatic scan.
3. **Refresh from effective definitions.** Simplify [sdk/reload.go](../../sdk/reload.go) to use the callback's patch and explicit resource refresh flags. Remove the inferred path-based grant merge and the SDK's implicit retention of compiled definitions after a callback replacement. Route refresh through the existing prepare-and-commit flow in [sdk/operations.go](../../sdk/operations.go). Use a copied definition for resource-only refreshes. Preserve the untouched namespace and keep the immediate host-update path in agreement with queued updates.
4. **Check all model-facing skill surfaces.** Verify that preparation uses one filtered catalog for the loader, dispatcher, URI mounts, and prompt guidance. Handle removing the last registration cleanly, including stale generated `load_skill` selections, while preserving an intentional loader deny across later grants. Keep built-in URI tools and bridge calls on the invoking agent's resource view. Ordinary filesystem paths fall under Phase 2.
5. **Cut over callers and docs.** Replace test fixtures that rely on implicit SDK discovery with explicit recipes. Add lists to Code examples and fixtures that expect disk skills. Update [bundled skills](../public/adk/03-reference/01-capabilities/04-skills.md), [catalog refresh](../public/code/03-reference/02-project/02-configuration-reloads.md), [configuration](../public/code/03-reference/02-project/01-project-configuration.md), and [usage](../public/code/03-reference/01-cli.md) wherever they describe discovery and assignments. Remove expectations for deduplication between discovered and recipe skills in the SDK, where the two sources no longer merge.

### Acceptance tests

| Scenario | Required observation |
| --- | --- |
| Inheritance and explicit clearing | Root override and child override replace the baseline independently. An omitted child list inherits. An empty list exposes no skill URI entries, loader, or compiled skill metadata. Go and YAML configurations agree. |
| Visibility across agents | In one workspace, a disk-only agent and a compiled-only agent can list and read their own skills. Cover `read`, `glob`, and `search` over `skills://`, exact-name loading, prompt metadata, and a bridge URI call. Include unknown and unassigned probes against an agent that can load another skill. |
| Policy and script execution | An agent deny or session ceiling prevents skill access even when listed. False overrides suppress assignment. Invalid positive overrides fail. Only a granted compiled script executes and emits its result, and revocation prevents later calls. Denying the loader leaves assigned URI resources available and removes the loader guidance. |
| SDK lifecycle | A disk skill in the workspace stays invisible to an empty root, spawned child, updated child recipe, and restored agent. An explicitly supplied disk definition still loads. Cover host and model spawn paths with existing lifecycle fixtures. |
| Skill-only refresh | An assigned directory gains a new reference, which becomes discoverable after the caller refreshes. An unassigned sibling with malformed frontmatter neither breaks this operation nor gains visibility. Compiled skills and disabled states remain the same. |
| Full configuration reload | A new valid skill stays invisible after reload until added to the invoking agent's config. Replace the list with an empty list and verify the next request, resource listing, loader, and dispatcher all reflect revocation. Verify that the same change leaves an already running sibling unchanged. |
| Failure and sequencing | A bad config or mount fails atomically and returns a detailed host error with a generic model notice. A queued reload waits for the current tool batch. Calls after commit see the new grants. |

Run focused tests in `./sdk`, `./sdk/skill`, `./sdk/tool/files`, `./code`, and `./code/yaml`, then a race run covering SDK reload and child lifecycle and a full Go test run for the cutover. Use deterministic model and tool fixtures for these access-control assertions.

**Validation.** Independent test-design and implementation reviews completed. The full SDK and Code test suites, focused race checks, all-provider CLI tests, and Go vet passed.

## Phase 2 · Apply assignments to workspace file tools

Pass built-in file tools an agent-scoped workspace view. The trusted loaders retain an unrestricted view for discovery and configuration binding. Track managed skill roots and subagent source files, including the mapping from a source filename to its declared agent name. Cover `.agents/skills`, `.zenloop/agents`, explicitly registered disk skill roots, and the host `.zenloop/config.yaml`, which can contain MCP credentials and assignment rules.

Allow reads of assigned skill and subagent assets by ordinary path. Filter directory listings and recursive traversal before returning entries, matches, counts, or cursors. Treat a directly requested unavailable asset like a missing path. Apply the check to both the supplied path and its resolved target so relative paths, absolute paths, parent traversal, and symlinks follow the same assignment rules. Reserve managed definitions and host configuration from model-facing `write` and `edit`. Keep normal project file behavior, including paths outside managed roots.

**Acceptance.** Exercise `read`, `glob`, `search`, and `view_image` with an assigned asset, a disallowed asset, and an ordinary file. Cover direct access, ancestor listings, recursive traversal, symlink aliases, and pagination after a grant changes. Verify that built-in mutations cannot change definitions or grants and that a bridge call sees the caller's scoped view.

Managed trees are read-only, including assigned references. Code also reserves
the trusted inputs of active team and workflow definitions, including referenced
files outside the standard project directories. Offline execution uses the same
policy inside the worker. Rebuild the worker image for this protocol cutover.

**Validation.** Independent reviews, SDK and Code suites, focused race checks,
and Docker qualification passed. The broader build matrix stops at the default
CLI's MCP dependency check.

## Phase 3 · Assign MCP servers in the agent definition

Add an inherited agent-level `mcp` list. A grant selects a configured server and makes its tools and resource/prompt helpers deferred by default. A granted canonical name in `tools` selects immediate exposure. Existing per-tool disable and deny rules still apply. An empty server list grants no MCP access. Remove the Code default that grants every configured connection to every agent.

Give each resource and prompt helper a server-bound identity. Replace the generic helpers that accept any server argument. Derive server summaries and deferred catalogs from effective grants, and use the same grants for native calls and bridge discovery and execution. Keep `search_tools` and `load_tools` as the MCP tool discovery and loading interface.

**Acceptance.** Use two local MCP fixtures and two agents with different server grants. Verify summaries, tool search, loading, execution, and resource and prompt helpers. Test denied tools on a granted server, immediate and deferred exposure, a server offering only resources or prompts, and bridge calls. A connection alone must grant no access.

## Phase 4 · Discover and activate assigned subagents

Use `subagents` for startup-active definitions and add `deferred_subagents` for assigned definitions that need activation. Mirror the distinction with `Subagents` and `DeferredSubagents` in the SDK. Resolve Markdown, YAML, and host-compiled recipes into the same named catalog. Active definitions contribute only names and descriptions to a dedicated system-prompt section. `spawn_agent` starts active definitions and keeps its existing task and lifecycle behavior.

Expose both assigned groups at `agents://<name>/AGENT.md` as read-only definitions with names, descriptions, and instructions. Use `read`, `glob`, and `search` to discover them. Add the selectable `load_agent` tool with `{"name":"reviewer"}` for exact-name activation. Commit successful activations after the tool batch so they appear in the next model request. Loading is idempotent, persists for the invoking agent, and ends when the assignment is revoked. Existing children keep their prepared definitions.

**Acceptance.** Verify prompt and `spawn_agent` visibility before and after loading disk and compiled definitions. Confirm the next-request boundary, the same-batch spawn rejection, per-agent visibility, unknown-name behavior, and revocation on reload.

## Phase 5 · Create subagents inline

Extend the same `load_agent` tool with `{"definition":{...}}`. Accept exactly one of `name` and `definition`. Inline definitions require a name, description, and instructions and can name registered tools, skills, subagents, and MCP servers. They inherit the caller's model and clients. Omitted capability lists are empty. The caller's assignments do not limit references to registered capabilities. The host's session policy still applies. Exposing `load_agent` therefore grants the authority to create children within that policy.

Keep inline definitions in memory for their creator's lifetime. Publish them through the same batch boundary, prompt, `agents://` view, and spawn path as activated definitions. An identical repeat is idempotent. Invalid references and conflicting definitions fail without partial changes. Resolve parallel requests deterministically in tool-call order. Keep the namespace read-only and use no draft files.

**Acceptance.** Create and spawn a child with a registered capability outside its creator's assignment. Reject unknown or session-denied references. Verify repeat loads, competing names, failed loads, visibility from another agent, and cleanup when the creator is deleted. Check a follow-up task to confirm the definition persists across tasks without a file.

## Review and completion

1. Review the phase's contract and concrete test scenarios before writing production code. Use an independent test-design review for substantial changes.
2. Implement the phase as a clean cutover. Update affected callers, tests, examples, and documentation together. Run focused tests and relevant race checks. Include the MCP-enabled CLI and build matrix when changing MCP registration.
3. Obtain a separate implementation review for substantial changes. Resolve findings and rerun affected checks. Record the completed phase and its validation here before moving to the next phase.

See [catalog refresh](../public/code/03-reference/02-project/02-configuration-reloads.md) and [bundled skills](../public/adk/03-reference/01-capabilities/04-skills.md) for the Phase 1 behavior. The [MCP guide](../public/code/03-reference/03-tools/02-mcp-configuration.md) describes current MCP configuration.
