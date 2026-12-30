# ZenLoop SDK internals

## Runtime package boundaries

| Responsibility | Start here |
| --- | --- |
| Identity allocation | [SDK authority selection](internal/identity/identity.go) chooses the authority for session and tool IDs. [The session entry point](session.go) owns cancellation and shutdown tracking. [Word IDs](wordid/wordid.go) supplies the readable allocator. |
| System prompt rendering | [Prompt rendering](internal/prompt/render.go) assembles resolved guidance and escapes runtime text. [Model request preparation](model_request.go) invokes callbacks and resolves tools. |
| Agent teardown | [Teardown state](internal/lifecycle/teardown.go) coordinates the close and delete transitions and completion signals. [Session lifecycle](lifecycle.go) owns locking, child shutdown, and resource cleanup. |
| Provider tool replay | [Tool replay](internal/toolreplay/replay.go) tracks the declarations, updates, and deferred exposures carried between model requests. [Request preparation](model_request.go) selects the conversation entries to replay. |
| Agent filesystem views | [Workspace views](internal/workspaceview/view.go) combine path reservations and cache per-agent scopes. [Runtime path selection](managed_paths.go) chooses which definitions and skills each agent can read. |
| Tool schemas | [Tool schema internals](internal/toolschema/) derive and compile schemas. [Tool authoring APIs](tool/) expose the typed contracts and registry that applications use. |

The internal packages have focused tests beside their implementation. The
session-level tests cover behavior across those boundaries.

## Runtime context

The SDK records changes to model-visible capabilities in the agent context.
Start with [runtime catalog updates](runtime_catalog.go), the
[runtime context record types](runtime_context.go), and the
[compaction package](compaction/README.md) for request rebuilding.

## How OpenCode and Pi expose runtime changes

Source checked on November 28, 2026 Pacific time. The links pin the reviewed
revisions of OpenCode's `dev` branch and Pi's `main` branch.

### OpenCode

- **Leading prompt and instruction changes.** Each request uses the selected
  agent's custom system text or a default template that adds guidance for
  specific built-in tools, plus the current instruction baseline. The runner
  refreshes effective state at each step and retry. When instruction sources
  change, OpenCode persists a rendered delta and sends it as a chronological
  system message. A completed compaction rolls current instructions into the
  next baseline and the request projection skips the superseded instruction
  messages. [Request builder](https://github.com/anomalyco/opencode/blob/d63a39e272cd5503486d525a454fc61212486dd6/packages/core/src/session/model-request.ts#L106-L135) · [Instruction delta](https://github.com/anomalyco/opencode/blob/d63a39e272cd5503486d525a454fc61212486dd6/packages/core/src/session/instruction-state.ts#L21-L87) · [Compaction commit](https://github.com/anomalyco/opencode/blob/d63a39e272cd5503486d525a454fc61212486dd6/packages/core/src/session/projector.ts#L1136-L1142) · [History projection](https://github.com/anomalyco/opencode/blob/d63a39e272cd5503486d525a454fc61212486dd6/packages/core/src/session/history.ts#L224-L239)
- **Skills and MCP.** The skill catalog and authorized MCP server guidance are
  instruction sources with initial entries and add, update, and removal deltas.
  Full skill instructions are loaded through the skill tool or an explicit user
  reference. The tool snapshot is resolved separately. MCP tools can be exposed
  directly or accessed through Code Mode, depending on configuration and
  permissions. [Instruction sources](https://github.com/anomalyco/opencode/blob/d63a39e272cd5503486d525a454fc61212486dd6/packages/core/src/session/context.ts#L183-L231) · [Skill catalog](https://github.com/anomalyco/opencode/blob/d63a39e272cd5503486d525a454fc61212486dd6/packages/core/src/skill/instructions.ts#L25-L79) · [MCP guidance](https://github.com/anomalyco/opencode/blob/d63a39e272cd5503486d525a454fc61212486dd6/packages/core/src/mcp/instructions.ts#L30-L106) · [Skill loading](https://opencode.ai/docs/skills/#loading)
- **Subagents.** The context hook adds permitted subagent definitions to the
  native `subagent` tool description. Spawning returns the child session ID
  through the tool and reports subsequent work as a background result. A newly
  configured definition can therefore change a native tool description, while
  starting an existing definition can communicate the live ID through history.
  [Subagent tool](https://github.com/anomalyco/opencode/blob/d63a39e272cd5503486d525a454fc61212486dd6/packages/core/src/tool/plugin/subagent.ts#L19-L59) · [Description hook](https://github.com/anomalyco/opencode/blob/d63a39e272cd5503486d525a454fc61212486dd6/packages/core/src/tool/plugin/subagent.ts#L211-L237)

### Pi

- **Prompt sections and native tools.** Pi diffs the current prompt sections and
  records a system-role patch when a section changes. Active tool additions and
  removals are also declared as transcript deltas. Providers and models that
  support in-conversation instructions get the patch in place. Other adapters
  fold it into the effective leading prompt. On supported Responses models Pi
  uses `additional_tools` or the native tool-search representation when those
  capabilities are enabled. The force-prompt option can replace the leading
  prompt for a run. [Prompt update contract](https://github.com/earendil-works/pi/blob/b9aae35961ad04dac4eba04fd64e66678efe9d12/packages/coding-agent/docs/extensions.md#L617-L659) · [Tool delta generation](https://github.com/earendil-works/pi/blob/b9aae35961ad04dac4eba04fd64e66678efe9d12/packages/agent/src/agent-loop.ts#L334-L383) · [Responses projection](https://github.com/earendil-works/pi/blob/b9aae35961ad04dac4eba04fd64e66678efe9d12/packages/ai/src/api/openai-responses-shared.ts#L170-L341)
- **Skills, MCP, and subagents.** Skills are advertised by name and description,
  with bodies read on demand. Pi's MCP documentation describes a compact server
  section updated at prompt start. Default Code Mode exposure lets tools arrive
  without changing that tool's declaration. Deferred and direct exposures use
  native tool declarations when needed. The CLI's example subagent extension
  discovers agent definitions during tool execution. Pi's separate P2 plugin
  exposes live status and team lists as tool actions and delivers reports as
  messages. [Skills](https://github.com/earendil-works/pi/blob/b9aae35961ad04dac4eba04fd64e66678efe9d12/packages/coding-agent/docs/skills.md#L37-L50) · [MCP exposure](https://github.com/earendil-works/pi/blob/b9aae35961ad04dac4eba04fd64e66678efe9d12/packages/coding-agent/docs/mcp.md#L202-L243) · [CLI subagent example](https://github.com/earendil-works/pi/blob/b9aae35961ad04dac4eba04fd64e66678efe9d12/packages/coding-agent/examples/extensions/subagent/index.ts#L617-L657) · [P2 agent tools](https://github.com/earendil-works/pi/blob/b9aae35961ad04dac4eba04fd64e66678efe9d12/apps/p2/plugins/subagents/tools.ts#L375-L405)
- **Compaction.** Pi saves the effective system message and tool state alongside
  its conversation summary and replays that snapshot at the new context head.
  The prompt and tool state are reconstructed independently of the model's
  summary prose. [Checkpoint snapshot](https://github.com/earendil-works/pi/blob/b9aae35961ad04dac4eba04fd64e66678efe9d12/packages/coding-agent/src/core/session-manager.ts#L1282-L1308) · [Checkpoint replay](https://github.com/earendil-works/pi/blob/b9aae35961ad04dac4eba04fd64e66678efe9d12/packages/coding-agent/src/core/session-manager.ts#L453-L465)

Both implementations show that an append-only transcript can carry live
changes while the runtime separately resolves the callable tool set. Their
checkpoint paths restore instruction or tool state deterministically. ZenLoop's
[proposed runtime records](../docs/.archive/runtime-context.md) use that separation and
let the compaction model explicitly discard individual records from memory.
A successful compaction renders the surviving state as the new system baseline.
The runtime continues to determine actual capability and permission state. These code paths show how other systems manage state. Relative cost and
latency for ZenLoop still require matched long-session measurements.
