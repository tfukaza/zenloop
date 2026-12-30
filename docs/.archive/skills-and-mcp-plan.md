# Bundled skills, optional MCP, and images: three-phase implementation plan

Status: Phases 1, 2, and 3 implemented. This is the consolidated implementation plan,
including the subsequent interface decisions. It supersedes
[bundled-resources-plan.md](bundled-resources-plan.md) and
[mcp-integration-plan.md](mcp-integration-plan.md); those documents remain historical.

## Goals and boundaries

Ship phase 1 independently, then build phase 2 on its execution infrastructure.
Phase 3 adds optional image input across messages, tools, and providers.
Skills and MCP remain distinct features: skills provide instructions, files, and
scoped scripts; MCP provides remote tools, resources, and prompts. MCP resources
are not mounted into `skills://` or `docs://`.

Keep ZenLoop headless first. The SDK supplies explicit APIs and execution
primitives; ZenLoop Code owns configuration, startup discovery, and MCP tool
loading. Registration, native model exposure, and invocation are separate states.
Keep startup selections distinguishable from runtime additions.

Implementers must recheck current code and upstream APIs before changing them.
Preserve unrelated workspace changes. Follow repository Go and test skills,
including independent test-design review before production changes and independent
implementation review afterward. This document authorizes no implementation by itself.

## Agent-facing tool contract

Code retains six baseline tools: `read`, `write`, `edit`, `bash`, `search`, `glob`.
The SDK has no general-purpose default toolset: applications register tools and
select capabilities explicitly, with conditional framework tools as below.

| Feature | Agent-facing tools | Exposure |
|---|---|---|
| Accessible skills | `load_skill` | Conditional, subject to capability policy |
| Accessible compiled scripts | `run_skill_script` | Explicit developer registration and selection required; exposed only with accessible compiled scripts |
| Declared subagents | `spawn_agent` | Existing conditional behavior |
| Structured final output | `submit_result` | Existing required behavior when configured |
| Code backend | `execute_code` | Explicitly selected; requires a configured backend |
| Background management | `wait_tool`, `wait_agent`, `list_background`, `cancel_background` | Explicitly selected |
| Resource/config reload | `reload_skills`, `reload_docs`, `reload` | Explicitly selected |
| Accessible deferred tools | Provider search or SDK `search_tools` and `load_tools` | SDK selects the discovery path using the model's capabilities and tool permissions |
| MCP capabilities | Server tools and five resource/prompt helpers | Explicit startup selection or permitted on-demand retrieval |
| Image input | `view_image` | Phase 3; default selection only when images are enabled, subject to explicit selection/policy |

MCP compiled into a binary without configured servers adds no MCP tools or
connections. Discovery is shared SDK infrastructure for all explicitly deferred
tools, including host-provided tools. Code retains its six immediate defaults;
accessible deferred tools conditionally add `search_tools` and `load_tools`.
Do not introduce a model-facing `describe_tool` or a `search_mcp_tools` alias.

## Portable deferred-tool contract

`sdk.Agent.Tools` contains immediate implementations. `sdk.Agent.DeferredTools`
contains permitted implementations whose native schemas become callable on
demand. Suggested mode advertises a tool name and short description when ZenLoop
manages discovery. Hidden mode keeps that tool out of the startup list.
Corresponding update fields preserve each mode. Names must be unique across
both lists. Code's `tools` and `deferred_tools` selections resolve names from the
same registry; existing `tools` configuration remains immediate.

`search_tools({filter?, cursor?})` searches accessible deferred names/descriptions
and returns canonical name, description, source, and loading state. Empty filters
list entries; exact-name lookup remains inspection-only. Use deterministic bounded
pagination and case-insensitive literal substring matching. Do not return schemas.

Known canonical names from skills or prompts can go directly to `load_tools`; prior
search is never required. Selected immediate names are accepted idempotently.

`load_tools({names: [...]})` validates the whole requested set before queuing native
exposure. Unknown or forbidden names reject the entire batch. Deduplicate names;
already-loaded tools succeed idempotently. Apply the union of successful loads
once after the current tool batch completes. Acknowledgements name selected tools
and explain next-request availability; never echo schemas or execute business
operations. Same-batch native invocation of newly requested tools is rejected.

Loading state belongs to the runtime agent, survives follow-up tasks and updates
for still-permitted deferred names, and is not inherited by siblings or children.
Removal or disabling clears it; re-enabling requires loading again. Recipe objects
are never mutated. Capability selection is access, not native exposure.

Native input schemas appear only in exposed native definitions, not search/load
results or repeated system metadata. Preserve necessary output-schema guidance
once for exposed tools. Hidden tools' schemas must not leak through generated
prompts or automatically advertised framework catalogs. Explicit code-side
schema inspection remains permitted for authorized tools. Framework-name collisions fail clearly.

Native and code invocation share authorization, validation, hooks, scheduling,
and cancellation. Native calls require exposure; permitted code invocation remains
independent of loading. Programmatic schema inspection remains available without
adding a model-facing describe operation. Provider-native deferred loading is a
separate optimization; it is not required for this provider-independent contract.

## Native tool retrieval follow-up

The [deferred discovery reference](../public/adk/03-reference/01-capabilities/02-deferred-tool-discovery.md)
describes provider-hosted search, suggested and hidden modes, and portable
discovery. Keep system guidance stable across successful loads. Native schemas
still need a callable provider representation. The [native tool loading benchmark](../../experiments/native-tool-loading/README.md)
compares leading declarations and replay placement separately from a text-only
directory change.

The preview uses explicit model options and keeps portable discovery as the
default. The intended follow-up is to default eligible direct Gemini models to
server retrieval after live qualification confirms behavior, cost, and latency.

## Phase 1: implemented resource and skills interface

The current contract is documented in [bundled skills](../public/adk/03-reference/01-capabilities/04-skills.md) and
[per-agent reloads](../public/code/03-reference/02-project/02-configuration-reloads.md). These replace earlier Phase 1 proposals.

- Standard roots are `.agents/skills/<name>/SKILL.md` and `.zenloop/docs/`, with
  `skills://` and `docs://` access in SDK and Code sessions.
- `skill.Definition` supports either `Path`, or `Instructions` plus optional
  `Files fs.FS` and compiled `Scripts []tool.Tool`.
- Skills remain on `sdk.Agent.Skills`; docs are on `sdk.Agent.Docs`.
- Catalogs and all reload operations are per agent. `Agent.Callbacks.ReloadConfig`
  returns an agent update; Code binds root and child file sources separately.
- `load_skill` is conditional. `run_skill_script` requires explicit developer
  registration/selection and accessible compiled scripts. Scripts use the common
  scheduler, hooks, work handles, waiting, and cancellation.
- `reload_skills`, `reload_docs`, and `reload` replace the previous selective
  catalog-refresh interface. They are optional, accept `{}`, and acknowledge
  queued application. Failed application preserves the previous snapshot.
- Startup Go-defined skills advertise short metadata. Disk skills and docs add
  namespace notices; later registrations do not expand the startup description list.

SDK skill metadata discovery uses the YAML frontmatter parser. General harness
configuration stays in `code/yaml`; MCP and image support are not implemented here.

## Phase 2: implemented deferred tools and optional MCP

The current API, configuration, headless behavior, execution/result cutover, and
measured memory footprint are documented in [Connect MCP servers](../public/code/03-reference/03-tools/02-mcp-configuration.md).
The provider-free [stdio example](../../sdk/examples/mcp/main.go) exercises direct loading
of a known canonical name, next-request native exposure, and a remote invocation.

- `sdk.Agent.Tools` and `DeferredTools` separate immediate and deferred registration.
  Search is metadata-only; explicit loading accepts known names without search.
- Optional `sdk/mcp` connects stdio and Streamable HTTP servers and supplies remote
  tools plus resource/prompt helpers. Code uses connected host-owned catalogs;
  CLI support is gated by `zenloop_mcp` or `zenloop_all`.
- Shared execution covers native, compiled-script, and sandbox invocations, with
  the same policies, hooks, scheduling, waiting, and cancellation.
- Low-level execution returns `tool.Result` with object data and optional ordered
  textual model content. Unsupported binary blocks remain in retained data with
  omission notices; native image delivery remains Phase 3.
- Catalogs remain fixed. Resource/config reloads do not reconnect servers. Human
  input flows, provider-hosted MCP, legacy SSE, and MCP Apps remain deferred.

Validation completed with local HTTP/stdio fixtures, race tests, vet, optional
build combinations, documentation checks, a deterministic headless example, and
independent test-design/implementation reviews. Client memory measurements exclude
external server processes and are documented as samples rather than guarantees.


## Phase 3: optional image-input infrastructure

The current image API and transport contract is
tracked in [image input](../public/adk/03-reference/02-models/05-image-input.md). Images default off; all four multimodal
provider adapters are covered. Sandbox and worker payload caps are configurable,
with unchanged defaults. Compaction has an independent vision opt-in.
