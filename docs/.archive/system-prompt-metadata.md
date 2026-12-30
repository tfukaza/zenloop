# Spec 1 · Stable system prompt with opt-in metadata

**Implemented in the SDK and Code.** See the [OpenAI placement benchmark](../../experiments/prompt-placement/README.md) and the [runtime context spec](runtime-context.md).

## Request composition before the cutover

| Content | Current source and behavior |
| --- | --- |
| Behavioral guidance | `AgentParameters.SystemPrompt`, replaced verbatim by `AgentCallbacks.SystemPrompt` when supplied. The callback runs before each primary model call and receives the task, upcoming call number, and history. |
| Working directory and definition name | SDK metadata defaults to the configured definition name. A `SystemMetadata` callback can replace it. Code binds its own callback to append the session working directory. |
| Identity | The SDK always appends the unique runtime agent ID after the other system sections. |
| Tools and skills | Visible tool names, descriptions, and output schemas appear in `<tools>` alongside native callable definitions. Selected skill names and descriptions appear in `<skills>`. Skill resource and script hints appear in `<system-metadata>`. Deferred tool exposure changes the tool text and the native definitions. |
| Subagents and channels | `spawn_agent` embeds permitted **definitions** in its description and argument enum. Running agents and channel IDs have no automatic system-prompt section. Code exposes its live directory through `list_agents` and visible broker channels through `list_channels`. Hosts can currently write their own lists in `SystemMetadata`. |
| Result protocol and continuation | Configuring a result schema adds `submit_result` and system guidance. A task review or a missing structured submission can put continuation text into the next call's system prompt. The two capability paths currently render different submission guidance. |
| Request-only notices | Context preparation, running background work, and committed catalog updates already append user-role `[System notice]` messages outside retained history. |

The old SDK assembled these in `composeSystemPrompt` and Code appended the
workspace through a callback. OpenAI still sends the system prompt as
`instructions`, native definitions as `tools`, and the conversation and live
notice suffix in `input`.

## Default and opt-in

On the first request, the SDK renders the configured guidance and resolved
session working directory in a fixed order. It can also seed explicitly
selected catalog sections in the supported provider projection. With a callback, its output is the guidance, including
an explicitly empty result. Render the cwd from the same workspace value tools
use, escaped and omitted if unavailable. This applies equally to the Go SDK and
Code, including children. A callback returning changing text intentionally changes
the system prompt.

`SystemPromptSections` is an allowlist of optional built-in sections. Expose it
as `system_prompt_sections` in Code YAML and `--system-prompt-section` in `zlc`,
repeatable for the root agent. An omitted field inherits the applicable Code
defaults, which start empty. An explicit empty list clears inherited sections.
CLI selection replaces the resolved root list when supplied. Apply runtime
updates atomically at the existing configuration boundary and preserve the option in restorable configuration. Adding a section to a
running agent emits records for it. Clearing the list changes startup selection. Validate unknown names and emit selected
sections in a canonical order independent of configuration order.

```yaml
root:
  system_prompt_sections: [identity, agents, channels]
```

| Section | Content and source |
| --- | --- |
| `identity` | Configured definition name and the local runtime agent ID. |
| `agents` | Permitted direct subagent definitions and addressable agents. Label recipe names separately from live IDs. Use Code's existing project directory when bound and the SDK's authorized session scope otherwise. |
| `channels` | Names and IDs visible to the invoking agent through its existing `Channels` authorization. With no broker, emit no section. A lookup failure on a bound broker surfaces through request preparation. |
| `skills` | Selected skill names and discovery entry points. Exclude skill bodies. |
| `mcp` | Visible MCP server names and tool or resource discovery guidance. Exclude credentials and server instruction bodies. |
| `tools` | Exposed tool names. Exclude deferred tools until loaded. |

Sort directory entries by stable name or ID and omit empty sections. Seed
selected sections from committed state. Keep a promoted snapshot stable until compaction. Other adapters carry the
snapshot in conversation. Channel creation, peer
membership, and catalog changes append records to the context window. Omitted
sections incur no initial rendering or lookup for system text. No global roster,
additional broker permissions, inbox IDs for other agents, message bodies, or
absolute resource paths enter these sections. Existing brokers and tool calls
remain the authority for what an agent can access.

Stock discovery continues through `list_agents`, `list_channels`, `spawn_agent`,
`search_tools`, and `load_tools` where enabled. Preserve skill discovery with
`skills://` where file tools are available and let `load_skill` omit `name` to
return the selected catalog's names and descriptions on hosts without file tools.
Keep named loading explicit and retain its existing result contract. Native tool
and permission resolution continue independently of the optional text. A running
agent's spawn does not change the enum of declared definitions. A change to that
enum, dynamic tool definitions, or the exposed native tool set can still affect
provider caching even when system text is stable. [OpenAI cache guidance](https://developers.openai.com/api/docs/guides/keep-prefix-unchanged)

Ambient metadata is absent on the initial request by default. Committed runtime
changes to tools, skills, MCP servers, agents, and channels enter the context
window as [typed runtime updates](runtime-context.md). A successful compaction
refreshes the baseline for the next context epoch. Direct OpenAI GPT-6 Luna
projects it into the system prompt, supported by the developer-role precedence
observed in the 500k probe. Other adapters carry the baseline in conversation.
Continuously changing state uses request-only notices. The completion contract
travels as a protected runtime fact, and runtime validation enforces it.

## Cutover

The SDK now renders the working directory and the `SystemMetadata` callback
family has been removed. Use `SystemPrompt` for application-authored system
guidance. Native tool resolution remains separate from startup catalog text.
The implementation tests default invisibility, explicit startup selection,
runtime deltas, prompt stability, provider role projection, and repeated
compaction.
