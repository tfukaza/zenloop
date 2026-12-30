# Goal

> Historical report: the fixed 32 MB RAM target and acceptance gate are retired. ZenLoop has no process RAM cap.

- Minimal bundle size, RAM/CPU usage (< 32 MB total RSS per ZenLoop process)
- The integrated resource gate uses 32,000,000 bytes per process (30.52 MiB).
  Its [completed Phase 4 evaluation](zengarden-integrated-evaluation.md)
  records RAM failures under heavier workloads; the target is not a general guarantee.
- Headless first
- Granular control
- Efficient + messaging = ideal for swarms
- Use container and OS primitves to enforce policies.

# Phase 0

- [x] agent loop
- [x] skill loading
- [x] read/write tools
- [x] async tool call
- [x] async subagents
- [x] compaction
- [x] system notice
- [x] inbox/channel messaging: [design and remaining phases](agent-messaging-plan.md), inspired by
      [Kaleado/nqueue](https://github.com/Kaleado/nqueue) and
      [Kaleado/nchat](https://github.com/Kaleado/nchat)

# Phase 1

- [x] cleaner tool def
- [x] Session-owned workspace and confined file/skill operations
- [x] typed return values from agents
- [x] Define system prompt composition and metadata callbacks

# Phase 2

- [ ] yaml templating
- [ ] tag agents
- [ ] tools to wait for event? Can just be idle. Do need a terminate tool to end process.
- [ ] Hook up everything to word id
- [ ] Unified OT
- [x] word based UUID
- [x] Termination condition
- [x] edit tool
- [ ] programatic tool call?
- [ ] Snapshot session/agent teams
- [ ] MCP

# ???

- [ ] Browser use
- [ ] ZenGarden daemon to provision agents like k8 and handle A2A IPC
- [ ] L1: in same container, L2: across containers/hosts
- [ ] ZenLoop Code
- [ ] Everything is a graph + queue
- [ ] https://github.com/Kaleado/nchat
- [ ] https://github.com/Kaleado/nbranch
- [ ] https://github.com/Kaleado/nchat

use queue for config update and bg tool result too
new config fields like context window size limit and output limit
agent discards tool results it deems irrelevant for compaction

## Prototype boundary

Phase 1 is an SDK-first, headless Go harness with one root agent per session,
client-managed conversations, local tools, skills, and four provider adapters.
Configuration uses Go values. The main runtime and reusable support live under
`/sdk`; the coding configuration/discovery layer lives under `/code`, and the CLI
consumes both. The SDK does not import the harness or YAML parser.
Go subagent definition graphs can be declared, validated, and inspected. The coding
harness automatically loads its fixed `.agent/` layout into those definitions.
Runtime children have independent histories and tasks, optional background work,
and retained completion delivery. Optional brokers bind directly to SDK agents.

This inventory was checked against the implementation and tests on 2026-10-30;
API/package and file-skill boundaries were updated for the phase 1 refactor on
2026-10-31; Go subagent declarations and automatic coding-harness discovery were
subsequently added in definition phases 2 and 3.
The Phase 1 section was previously empty: implementation coverage alone cannot
prove that every capability was originally requested. Disk transcript logging
and preflight token counting were explicitly confirmed as required during this
audit. Replacing existing message contents was explicitly excluded. The scope
and complexity findings below remain visible rather than treating existing code
as evidence that its design is necessary.

The top-level Key Features list is a roadmap. Current Phase 1 coverage is:

| Roadmap feature  | Current support                                                                           |
| ---------------- | ----------------------------------------------------------------------------------------- |
| Agent loop       | Implemented, including multi-round tool use and follow-up runs                            |
| Skill loading    | Implemented through discovery and explicit on-demand loading                              |
| Read/write tools | Implemented for local UTF-8 files; shell is also available                                |
| Async tool calls | Bounded foreground batches and optional owned background tools with completion delivery   |
| Async subagents  | Independent runtime children, retained tasks, explicit waits and completion delivery      |
| Compaction       | Application-controlled selection/removal hooks only; no automatic policy or summarization |
| System notice    | Request-only notices; queued messages, configuration updates and background completions   |
| Messaging        | Embedded/ZenGarden inboxes and channels, SDK binding and event-driven history delivery    |
| MCP              | Not implemented                                                                           |

## Implemented functionality

### Optional embedded messaging

- `messaging.Broker` and `messaging.Agent` define backend-neutral registration,
  sender-bound publication, non-draining inspection, callback consumption, and
  joined shutdown. `embedded.New` explicitly constructs a local broker;
  `SessionConfig.Messaging` binds it to SDK delivery. Importing the API starts no workers.
- Each registration has an opaque inbox identity. Duplicate active identities
  fail; unregistering discards pending messages and permanently invalidates old
  handles. Unregistration rejects an active consumer without changing state.
- Urgent and normal lanes preserve FIFO order within a lane. The Go-configured
  default is urgent. Reads bound message count and body bytes and cannot skip a
  message to fit a later one. `Consume` can wait on notifications or make one
  immediate check; urgent-only reads exclude normal messages.
- A successful handler consumes exactly its reserved batch, including when
  cancellation races its return. Handler errors or panics preserve originals;
  handlers own atomic/idempotent external saving. No processing acknowledgment,
  lease, automatic retry, or persistence is implemented.
- Positive agent/channel-count, global/inbox pending-count/body-byte, and message-body
  limits bound storage, including reservations. Identities are bounded to 128
  bytes; bodies and identity map keys are detached from caller backing strings.
- `Authorize`, `BeforePublish`, and `OnEvent` are optional typed callbacks outside
  broker locks. Config values are snapshotted; closure state remains host-owned.
  Backend cancellation ends admission, cancels operations, joins callbacks, and
  releases queued state. `Close` bounds waiting without abandoning cleanup.

- Named channels support atomic create/subscribe, filtered discovery, independent
  fanout, unsubscribe, and owner/host deletion. Channel defaults are normal urgency
  and no sender echo, with typed creation overrides. Explicit setting conflicts
  reject membership changes. Late subscribers receive no retained history.
- A broadcast shares one immutable body and ID while pending quotas count each
  recipient's copy. Zero recipients fail explicitly. Channel messages use the same
  FIFO lanes as direct messages and preserve their original destination ID.
- Unsubscribe waits for that member's affected save callbacks and then discards
  its unread channel deliveries. Deletion fences new channel work while waiting
  for affected saves; ordinary deletion rejects unread copies, explicit discard
  permits removal. Cancellation/failure restores availability. Consumption cannot
  skip a closing-channel FIFO head. Ownership belongs to the original registration;
  channels survive its departure without transferring to a reused agent name.

See the [inbox API](agent-messaging-plan/01-broker-inboxes.md) and
[channel contracts, demo and measurements](agent-messaging-plan/02-channels-ownership.md).
The 32 MB full-process target remains an integrated-workload gate, not a guarantee
established by queue allocation benchmarks.

### Optional ZenGarden prototype

- A separately imported standard-library `remote` client implements the same
  broker/agent interfaces; its Valkey dependency lives only in the separate
  ZenGarden service module. Explicit construction, typed Go configuration, and
  the embedded backend remain supported.
- Local Unix sockets, bounded process-shared connections, service-owned policy,
  persisted inboxes/channels/operation results, AOF fsync-before-success, and live
  client recovery after service/Valkey restarts. Shared payloads serve independent recipient deliveries and read-result replay.
- One heartbeat per client process; defaults are 5-second interval, 60-second
  lease and 30-second recovery budget. Expiry fences/discards that client's
  registrations and pending deliveries. Other recipients' deliveries survive.
- Remote subscribe/discovery/unsubscribe/deletion match the embedded channel
  contract. Save-aware lifecycle waits release the client control slot and resume
  after restart; trusted host administration can delete orphaned channels.
- Protocol/store version 2 requires a fresh directory, preserving rejected old
  stores without migration or reset. Positive MaxPendingChannelOperations bounds
  retained lifecycle waits. See the [channel/recovery contract](agent-messaging-plan/03b-channels.md). No
  client-crash restoration, cross-store transaction, public network deployment,
  or full-workload RAM guarantee is implied by this prototype.

### Sessions, agents, and runs

- `sdk.NewSession` requires a backend context and one root `*sdk.Agent`.
  The reusable recipe has top-level name/description, `agentctx.AgentParameters`
  (model, static system prompt, limits, timeouts), selected tools/file skills,
  typed callbacks, and Go subagent definition references. Construction snapshots
  the complete reachable graph; model/tool implementations and captured callback
  state remain shared.
- Runtime metadata and parameter inspection use `Name`, `Description`, and
  `Parameters`, including `Session.Name()`, `Session.Description()`, and
  `Session.Parameters()`. Editing a source definition does not reconfigure a run.
- `SessionConfig.WorkingDir` selects one existing directory shared by all session
  tools. Empty resolves to process cwd once at construction. The session owns its
  `workspace.FS` root handle; no process-wide `os.Chdir` is used. Separate sessions
  can select independent directories.
- Sessions and agents have stable identities; each invocation has its own run
  identity. Multiple independent sessions may coexist in one process. The agent
  snapshot retains `ParentID` as future-subagent scaffolding; it is empty for the
  root and does not imply subagent creation support.
- `Start` appends one user message and returns an asynchronous run handle.
  One run or idle edit may own an agent at a time; overlapping starts return
  `ErrBusy` without queuing or adding a message.
- Successful runs permit follow-ups using the same working conversation.
  Failed or canceled agents retain inspectable state but reject further starts.
- Run handles expose status, cancellation, completion, and repeatable waits for
  a retained result. Results include text, usage, model/tool call counts, and
  the normalized stop reason. Waiting-context cancellation affects only that wait.
- Backend/session cancellation ends admission and cancels owned work. `Close`
  also joins active runs and idle editing callbacks, then closes transcript and
  filesystem handles; its context bounds waiting. A timeout can be followed by
  another `Close` to finish cleanup. Custom Go implementations must cooperate
  with cancellation.
- Agent snapshots, current history, root roster, run handles, and results are
  inspectable. Mutable public projections are independently owned; opaque native
  replay remains immutable. Completed runs stay retained in memory.

Sources: [session/task lifecycle](../../sdk/session.go), [task handles](../../sdk/task.go),
[agent loop](../../sdk/agent.go). Coverage: `TestAsyncRunRetentionAndWaitIsolation`,
`TestSessionShutdownWaitsForCleanup`, and `TestConcurrentAdmissionAndInspection`.

### Go subagent declarations

- `Agent.Subagents` holds direct `[]*sdk.Agent` references.
  Self-reference, cycles, and shared definitions are supported. Preparation visits
  each source definition once per session, preserving edges and declaration order.
- Every reachable definition receives full local constructor validation: a required
  model, execution defaults/limits, tool schemas, and skill metadata. Children do
  not inherit the parent's model. Errors reject construction as `ConfigError`.
- Every child has nonblank name/description. Nil children and duplicate sibling
  names are rejected; names are case-sensitive and scoped to a parent's list.
  Root metadata remains optional unless that root also appears as a child.
- Static `Tool.Definition()` metadata is evaluated, but preparation does not call
  models, execute tools or behavior callbacks, read skill bodies, or create child
  runtime instances. Cancellation is checked during preparation.
- `Session.Subagents()`, `AgentSnapshot.Subagents`, and callback/tool
  `agentctx.Agent.Subagents` expose independent direct-child
  `[]agentctx.SubagentInfo` values with name/description only. They do not expand
  cycles or expose runtime IDs.
- Source-definition edits after construction cannot change prepared graphs.
  Existing implementation-sharing contracts remain; copying does not clone
  mutable callback captures or model/tool objects.
- `Session.Agents()` lists retained runtime instances, including spawned children.
  Available definitions advertise `spawn_agent` in the existing tools section;
  file-defined names remain confined to the coding harness. See
  [background work](../public/adk/03-reference/03-runtime/07-background-work.md).

Sources: [definition preparation](../../sdk/definition.go),
[phase 2 design](agent-definition-plan/02-subagent-declarations.md).

### Model/tool loop and failures

- The loop sends the selected working conversation, tool definitions, and a
  separately composed system prompt. User messages, assistant outputs, and tool
  results are retained between rounds and successful runs.
- A model response either completes the run or supplies a tool batch followed by
  another model request. Tool results are appended in original call order.
- A bounded worker set executes tools concurrently, including file writes and
  shell commands. The entire batch finishes before the next model request.
  Applications own synchronization of shared resources.
- `tool.Tool` and `tool.Func` support application-defined, JSON-object-returning tools
  with JSON Schema definitions. The registry rejects duplicate/invalid names,
  snapshots definitions, and requires an object parameter schema.
- The registry compiles frozen parameter schemas once and validates JSON object
  arguments before execution, using Draft 2020-12 by default with format assertions
  and schema-local references only. Invalid schemas fail construction; invalid
  arguments return recoverable tool errors without invoking handlers. Validation
  preserves number precision and does not coerce values or populate defaults.
  `DecodeArguments` supports strict struct decoding; individual tools validate
  business rules and representation constraints such as integer overflow.
- Unknown tools, invalid arguments, tool panics, failures, and timeouts become
  error results the model may recover from. Attempted tool calls are counted.
- Provider/protocol failures, incomplete output, refusal/blocking, run cancellation,
  and exhausted model-call budgets terminate the run. Incomplete responses and
  batches without budget for a subsequent model call do not execute tools.
- Supported native data from failed provider responses remains inspectable when
  available. Completed tool side effects are not rolled back. There are no
  automatic provider retries or automatic provider continuation requests.

Sources: [loop](../../sdk/agent.go), [tool executor](../../sdk/executor.go), [tool contract](../../sdk/tool/tool.go).
Protocol DTOs are `model.ToolDefinition`, `model.ToolCall`, and `model.ToolResult`.

Executable definitions are `tool.Definition`; optional `DescriptionCallback`
receives an owned agent snapshot with the upcoming model. Registration freezes
schemas without invoking callbacks. An internal metadata renderer resolves the
callbacks and rebuilds tools/skills before every model call, using the same
resolved definitions for the prompt and provider roster. Callback errors and
cancellation prevent generation. Callbacks survive wrappers, recipe inspection,
updates, and subagent bindings; wire definitions contain no functions.
`model.Model` requires `ModelID() string`, returning the configured identifier
without I/O, and `Generate`. Wrappers forward the underlying ID.

The default coding tool set is `read`, `write`, `edit`, `bash`, `grep`, and
`glob`. Older `read_file`, `write_file`, and `shell` selections are rejected.
Existing SDK type/helper names remain unchanged. Numbered paginated reads,
structured Go-regex grep results, recursive glob matching, search bounds, and
workspace traversal rules follow [the coding tool contract](../public/code/03-reference/03-tools/01-default-coding-tools.md).
Raw `workspace.FS.ReadText` and skill-loading contents remain unchanged.

The default `edit` tool modifies one existing workspace file using search/replace
or a single-file apply_patch-style update. Matching tiers, ambiguity rejection,
size bounds, byte preservation, structured results, and OpenCode attribution are
specified in [the edit contract](../public/adk/03-reference/01-capabilities/03-file-editing.md). `workspace.FS.UpdateText`
serializes with `WriteText`, validates the entire result before writing, and never
creates files. Filesystem I/O failures may have partial effects; external writers
remain uncoordinated.
Coverage: `TestConversationAndToolRecovery`, `TestBoundedConcurrencyAndStableResults`,
`TestTerminalFailures`, and `TestProviderFailuresAndNoHiddenRequests`.

### Providers, reasoning, and configuration

- Direct HTTP adapters use OpenAI Responses, Anthropic Messages, Gemini
  Interactions, and Mercury Chat Completions. OpenAI and Gemini use `store=false`; the client supplies history.
  Gemini does not use `generateContent` or server-managed conversation chaining.
  Adapters use standard-library HTTP/JSON without vendor SDK dependencies. HTTP
  failures expose `provider.APIError`; cancellation/transport errors retain identity.
- Each adapter accepts an explicit model ID, optional `credential.Source`, base URL,
  custom HTTP client, output limit, and ZenLoop-owned typed options. Nil sources use
  the provider's OS keychain entry. Direct APIKey fields, API-key environment fallback,
  and built-in env/file credential sources are removed. Sources resolve before
  generation and counting HTTP requests. Helper failures never fall back to keychain.
  Model selection is never automatic.
- Native assistant response items/blocks/steps retain reasoning signatures,
  encrypted/redacted reasoning, original tool arguments, ordering, and unknown
  nested fields for replay. Mercury retains complete native assistant messages.
  Readable reasoning summaries are separate projections.
- Response metadata exposes IDs, model, native status, service tier, and available
  reasoning/cache/input-transformation diagnostics. Usage includes provider totals
  and optional reasoning/cache counters, preserving absence versus reported zero.
- Constructors snapshot mutable options, schemas, slices, and extension JSON.
  `ExtraBody` supports disjoint native option extensions; conflicting leaves and
  harness-owned request fields are rejected. Remaining model-specific validity
  is determined by the provider; forwarding an option does not implement a new
  harness capability.
- Unsupported generated content/actions terminate with an error rather than
  adding hosted tools, multimodal handling, or background execution implicitly.
  Editing context does not repair provider-signed prefixes or strip reasoning.

| Adapter             | Typed provider controls                                                                                                                                                                                      |
| ------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| OpenAI              | Reasoning effort/summary/context; text verbosity and structured format/schema; temperature/top-p; parallel tool calls, tool choice and strict tool schemas; service tier; prompt-cache key/options/retention |
| Anthropic           | Thinking mode/budget/display/block binding; output effort and JSON schema; tool choice/parallelism and strict schemas; temperature/top-p/top-k; stop sequences; service tier; cache control; beta headers    |
| Gemini Interactions | Thinking level/summaries; seed and stop sequences; tool-choice mode/allowed functions; response format/MIME/schema; service tier                                                                             |
| Mercury             | Reasoning effort and summary/wait controls; temperature and stop sequences; tool choice and strict schemas; text/JSON/schema response format                                                                 |

Gemini explicit cached-content references and `generateContent` thinking controls
are not supported. OpenAI cache prewarming that suppresses generation is rejected.
Provider caching controls do not imply a separate ZenLoop response-cache subsystem.

Sources: [adapters](../../sdk/provider), [provider configuration and replay](../public/adk/03-reference/02-models/01-provider-models.md).
Coverage: `TestLosslessReasoningAcrossToolRounds`, `TestProviderOptionsAreFrozenAndMapped`,
`TestInvalidProviderOptions`, and `TestUnsupportedNativeResponsesRemainInspectable`.

### Local tools and skills

- `read` streams numbered UTF-8 ranges with an inclusive end line, default
  2,000-line page, configurable text budget, and next-line/truncation metadata.
- `write` creates or replaces a whole UTF-8 file. Empty content is valid;
  parent directories must already exist. Writes serialize with `edit` updates
  through the session filesystem; external writers remain uncoordinated.
- `grep` and `glob` search in Go without external executables, include hidden and
  ignored files, skip discovered symlinks/special files, and exclude `.git`.
  Structured results report bounds and skipped files; filesystem errors can carry
  partial results.
- `bash` explicitly grants host access. It invokes `bash --noprofile --norc -c` on Linux/macOS,
  starts in the session working directory, and retains host permissions. Its host
  environment allowlist defaults to PATH, HOME, TMPDIR, TMP, TEMP, LANG, LC_ALL,
  and TERM; an explicitly empty list inherits no host variables. It accepts no per-call `cwd`. It returns stdout, stderr, exit code,
  and truncation flags. Capture is bounded while excess output is drained;
  cancellation and cleanup stop the process group.
- File tools and skill operations accept only workspace-relative paths. Empty,
  absolute, and escaping paths are rejected. `os.Root` handles directory
  containment, following relative symlinks only within the workspace and rejecting
  absolute symlink targets. Unix named pipes are rejected without blocking, and
  regular-file verification precedes truncation. New files use 0644 subject to
  umask; existing modes survive replacement.
- This filesystem helper is not an OS sandbox for custom Go code, shell commands,
  mounts, or hard links. There are no exclusion patterns or unrestricted built-in
  file-tool modes; optional command isolation with the Docker backend is documented in [execution isolation](../public/code/03-reference/03-tools/03-command-sandboxing.md).
- Skill discovery reads `<root>/*/SKILL.md`, validates frontmatter/names, and
  rejects duplicates. Only skill names/descriptions enter composed system guidance.
- `load_skill` loads the full UTF-8 instruction file on demand with a 1 MiB default
  limit and its workspace-relative resource directory. Existing read/shell tools
  access references and scripts. Loading does not execute code, install further
  tools, or grant permissions; `allowed-tools` is informational.
- SDK consumers supply `Agent.Skills` as selected
  `skill.Definition{Name, Description, Path}` references to workspace-relative
  `SKILL.md` files. No instruction strings or loading callbacks are supported.
  SDK construction reads no skill files and registers `load_skill` for a nonempty
  list; runtime reads recheck filesystem confinement.
- `code.LoadSession` automatically discovers `.agent/skills/*/SKILL.md` beneath
  the session directory, through a confined temporary workspace handle. Agent
  `skills` lists select metadata from those files; missing optional directories
  are allowed, while present invalid files and unresolved selections fail loading.
  Skill bodies remain on-demand runtime reads. `code.DiscoverSkills` remains a
  lower-level explicit-directory helper for custom hosts.
- Tool handlers receive `tool.Context`, embedding cancellation/deadlines and
  carrying `CallID`, owned `Agent *agentctx.Agent` metadata, and session-owned
  `Files *workspace.FS`. Custom tools can use the same confined helpers and must
  not close the shared filesystem. Shared metadata types live in `agentctx`
  without compatibility aliases in the root package.

Sources: [built-in tools](../../sdk/tool), [skills](../../sdk/skill/skill.go).
Coverage: `TestFileTools`, `TestShellCancellationKillsDescendants`,
`TestProgressiveLoading`, `TestDiscoveryErrors`, and `TestSkillToWrittenArtifact`.

### Working context and callbacks

- The agent retains one editable working conversation in memory. Message IDs
  remain stable across moves; removal releases the working list's references.
  `History` and `ContextWindow` return current owned inspection snapshots.
- Scoped context editors support inspecting IDs/messages, appending/inserting new
  user messages, selecting a subset in an explicit order, removing messages,
  moving a message before another, and moving a message to the end.
  Existing user text and tool-result content cannot be replaced through the editor.
- Backward message/unit cursors inspect snapshots. Unit selection, removal, and
  movement keep a tool-calling assistant message and its result batch together.
  Structural validation rejects orphaned, incomplete, or mismatched tool exchanges.
- Idle editing reserves the agent. Editors expire when their callbacks return;
  overlapping work is rejected and session shutdown cancels/joins the callback.
  Successful individual operations survive subsequent callback errors. Invalid
  idle context can be repaired before starting another run.
- Before each model call, `PrepareContext` may select/reorder the working context
  and return request-only notices. `SystemPrompt` and `SystemMetadata` then see
  independent snapshots of updated history; `BeforeModel` sees the frozen request.
- All callbacks receive one context embedding `context.Context` and an independent
  `agentctx.Agent` configuration/identity snapshot referencing `agentctx.Session`.
  Events carry identity in `EventContext` and diagnostic payload in `Event`.
- The core composes `<system-prompt>`, `<system-metadata>`, `<tools>`, and `<skills>`
  in that order, including empty sections. Tools include full schemas and still
  use native tool APIs. Skills include names/descriptions only. The complete prompt
  uses provider-native system input, never ordinary user messages or history.
- `SystemMetadata` defaults to `DefaultSystemMetadataCallback`, reading the agent
  name and absolute session working directory resolved at creation. It reads
  `ctx.Agent.Name` and `ctx.Agent.Session.WorkingDir`. Custom callbacks may
  replace it, return empty text, or call the default and extend its output.
- YAML guidance populates `Parameters.SystemPrompt`. A nil system-prompt
  callback uses this static text; an explicit callback overrides it, including
  empty output. Prompt callback contents remain verbatim; automatically generated
  fields are XML-escaped. Callback errors prevent generation without fallback.
  Resolved prompts remain separate from working history.
- Notices are trailing user-role inputs marked `[System notice]`. They are not
  retained in working history, transcript logs, or subsequent requests unless
  supplied again. There is no asynchronous notice queue.
- Synchronous run/model/tool events expose execution IDs, call details, durations,
  errors, usage, and model-completion reasoning/diagnostics. Events serialize per
  agent and run outside state locks. Callbacks must not panic or wait for their
  own run; completion includes final callback delivery.

Sources: [context operations](../../sdk/context_window.go), [editing lifecycle](../../sdk/context_lifecycle.go),
[callbacks](../../sdk/agent.go). Coverage: `TestContextEditingPreservesOrderAndPartialChanges`,
`TestContextPreparationNoticesAreRequestLocal`, `TestContextAtomicUnitTraversalAndSelection`,
and `TestReasoningEventsCannotMutateHistoryOrUsage`.

### Input counting and optional disk transcripts

- `PreparedRequest` freezes the full upcoming request. `TokenCount` explicitly
  requests a native input count without generating output; `CachedTokenCount`
  reads known/unknown state without network access. Successful counts are cached
  per prepared request and simultaneous callers share an in-flight attempt.
- The initiating caller owns counting cancellation; other callers may cancel
  their waits. Explicitly reported input usage updates that request's count after
  generation. Counts describe that request, not the next edited window.
- OpenAI and Anthropic implement native preflight counting. Gemini Interactions
  returns unsupported for preflight and retains reported usage instead.
  Counting is not automatic and does not enforce a context-window budget.
- `SessionConfig.TranscriptDir` optionally creates a session directory and an
  append-only JSONL file per agent. With logging disabled, no transcript files
  are created and removed working messages are not archived by the harness.
- Logging records original provider-neutral messages once and structural edits
  as affected IDs/anchors, plus creation and per-request token-count records.
  Original content remains on disk after pruning; opaque replay data, request-only
  notices, and separately composed system prompts are excluded.
- A validated mutation is logged before being applied. Failed writes leave that
  operation uncommitted without snapshot/rollback copies; earlier successful
  operations remain applied. Disk writes occur outside the agent state mutex,
  while the editing/run reservation preserves ordering. `Session.Close` joins
  owned work and closes the transcript file.
- Transcript errors fail an operation/run without erasing already consumed model
  usage or model-completion events. Logs are inspection records, not restartable
  checkpoints: no loading, replay import, revision browser, undo, or recovery API.

Sources: [prepared requests](../../sdk/prepared_request.go), [count capability](../../sdk/model/prepared_request.go),
[transcript writer](../../sdk/transcript.go). Coverage: `TestPreparedRequestCacheAndIsolation`,
`TestPreparedRequestSharedCountAndWaitCancellation`, `TestProviderCountingPreservesNativeInput`,
`TestTranscriptRecordsOriginalsAndStructuralEdits`, and `TestTranscriptFailurePreservesWindow`.

### CLI, builds, and configuration boundaries

- The headless CLI supports `run`, `providers`, `banner`, and help. One prompt comes from
  `--prompt` or stdin; it runs one session invocation. Output is text or JSON;
  errors/activity go to stderr. Failed JSON runs include an error and partial
  statistics, with a nonzero exit status.
- `zenloop banner` simulates a persistent bed of sand at the terminal's full width.
  Each character has 4-by-4 fixed-area columns; height determines sand volume.
  A half-embedded radius-0.45 sphere traces clockwise circles with 2.7-cell-height
  spacing and smooth seeded radial deviations bounded to 0.12. Each circle follows
  cubic ease-out motion with fast starts and slow finishes. Neighboring circles
  overlap for 25% of their individual durations within the fixed circle phase;
  their independent rake positions produce no connecting strokes. Settling respects
  both active contacts during overlap. A rectangular rake sweeps left to right with
  the same cubic ease-out, 0.6-unit length, 4.5-unit contact width, height near 2.4, smooth seeded side-to-side wobble bounded to 0.24 rows,
  and small scrape irregularities. The wobble is sampled at physical substeps even
  during fast eased motion. Its wider contact
  leaves an approximately three-row level interior after edge slumping.
- Sand settles downhill above a 30-degree repose angle. Seeded neighbor order,
  bounded transfer strengths, and outward bank variation add natural irregularity.
  A closed padded bed retains offscreen sand. Motion steps are at most half the
  smallest subpixel dimension. There is no analytical target-wave or reveal mask.
- Height-derived normals and an upper-left light produce pale grayscale 220–252.
  Each cell fits a half/full/quadrant block and two colors. Sparse small ASCII
  grains decorate only low-contrast cells; their spatial pattern is stable at rest.
  A fresh seed is chosen for each invocation; fixed private seeds reproduce tests.
  Rendering does not consume the physics random stream.
- Seven black letters land left to right, 150ms apart. Each shallow impact displaces
  real sand and launches four ballistic ASCII grains carrying 10% of the displaced
  volume. Gravity returns that volume to the bed before the animation ends.
  Letters remain readable over the locally lit surface, above any grain overlays.
- Playback uses 137 fixed 50ms frame deadlines (about 6.85 seconds): 90 circle frames,
  20 rectangular-rake frames, four settling frames, 21 letter-impact frames, and
  two final settling frames. Animation requires terminal output, a set `TERM`
  other than `dumb`, and absent `NO_COLOR`. Otherwise the seeded simulation runs
  without waits/intermediate rendering and prints its completed uncolored state.
- Linux/macOS terminal dimensions are sampled once; height is at most 19 rows with
  room below the artwork. Pixel cell aspect is used when reported, otherwise 1:2.
  Nonterminal output and other operating systems use an 80-by-19 fallback. Narrow
  terminals reduce letter spacing, clipping only below seven columns. No provider,
  credentials, stdin, configuration files, or SDK banner API are needed for playback.
- `zenloop banner --interactive` opens a flat sand bed in an alternate terminal
  screen. Left mouse press/drag traces a spherical rake; release lifts it, and
  separate strokes have no connecting groove. Arrow keys move the same invisible
  sphere by one terminal cell, clipped to the visible bed. Mouse coordinates use
  xterm SGR button-motion reports. Physics and glyph rendering reuse the banner
  simulation, with downhill settling between input events. `q` and Ctrl-C exit.
  Linux/macOS terminal stdin and color terminal stdout are required; redirected
  input/output is rejected before changing terminal modes. Input polling is bounded
  to 50ms, without background readers. Exit and errors restore input settings,
  disable mouse tracking, show the cursor, and return to the original screen.
- Flags select session working directory, transcript directory, JSON output,
  verbosity, and root-only provider/model/endpoint/prompt/tool/limit overrides.
  `--cwd` anchors discovery at `.agent/config.yaml`, direct
  `.agent/subagent/*.md` files, and `.agent/skills/*/SKILL.md`; no ancestor or home
  directories are searched. `--config` and `--skills-dir` have been removed.
  `code.LoadSession` returns editable `sdk.SessionConfig`; `code.NewSession`
  additionally constructs the SDK session. The temporary discovery filesystem is
  closed before returning, and `sdk.NewSession` owns a separate runtime handle.
  The harness binds each selected definition through its compiled adapters without
  inference; optional Go `Model` and `ConfigureModel` overrides are available. A
  single compiled provider is inferred when a selected descriptor omits one;
  otherwise provider selection is explicit. Provider-specific typed options remain
  Go adapter configuration, not file fields.
- Credential references are loaded only from `--credentials-file` or
  `ZENLOOP_CREDENTIALS_FILE`, with the flag taking precedence. Entries contain
  argument-array helper references only; omitted providers use native OS keychains.
  `auth login PROVIDER [--stdin]` saves to the local keychain, `auth logout PROVIDER`
  deletes that local entry, and `auth status --json` inspects only metadata/source
  configuration. Helpers keep lazy refresh and bounded timeouts. Repeated
  `--shell-env` flags replace the shell allowlist. No plaintext storage fallback,
  automatic credential import, unlock dialogs, or provider probes are performed.
  See [credential contracts and CI/CD](../public/code/03-reference/02-project/03-provider-credentials.md).
- CLI provider tags are additive: `zenloop_openai`, `zenloop_anthropic`,
  `zenloop_gemini`, `zenloop_mercury`, and `zenloop_all`. An untagged CLI includes all providers; vendor-tagged builds restrict the set. Library
  consumers select adapters through imports; no adapter depends on a vendor SDK.
- Runnable single-provider examples and an application-owned locking example
  demonstrate composition without adding coordination to the runtime.
- `.agent/config.yaml` is the shared coding-harness baseline, with no `defaults`
  section. The root applies Go/CLI overrides; each file child applies its own
  settings to the baseline, never parent settings or root flags. Model and limit
  fields merge individually; lists replace, and `[]` clears. Child frontmatter
  requires its own name/description; a blank body inherits the baseline prompt.
  Missing root configuration retains the standard `read`, `write`, `edit`,
  `bash`, `grep`, and `glob` tools, helpful-agent prompt, and execution limits, but supplies no model
  ID. Skills and subagents start unselected. Named subagent lookup is file-only;
  compiled definitions use direct pointers. All discovered syntax, settings, and
  references are validated before model binding, while binding is limited
  to the selected graph. There is no automatic `.env` loading, interactive agent
  TUI, automatic file watching, or automatic model-ID selection. Explicit
  `code.ReloadSession` applies validated YAML updates at the next model turn,
  preserving Go callbacks and reapplying supplied Go overrides and helpers.

Sources: [CLI](../../code/cmd/zlc), [harness configuration](../../code/config.go),
[harness configuration](../../code/config.go), [build checks](../../scripts/check-builds.sh),
[examples](../../examples).
Coverage: `TestCLICompositionAndStdin`, `TestCLIErrorsAndHelp`, and `TestCLIJSONFailure`.
Banner coverage includes `TestCLIBanner`, `TestSandSeedAndRendering`,
`TestSandGrainTexture`, `TestSandCircleImperfections`, `TestSandRectangularRake`,
`TestSandRandomizedGravity`, `TestSandLetterImpacts`, `TestSandGrainFlight`,
`TestSandAirborneRendering`, `TestSandSphereDisplacement`, `TestSandSettling`,
`TestSandFieldLighting`, `TestSandSceneSequence`, `TestSandBannerPlayback`,
`TestSandBannerDimensions`, and the retained glyph, terminal-policy, cancellation,
and output-error tests. Motion timing also has `TestSandEaseOut`,
`TestSandStaggeredCircleProgress`, `TestSandCircleOverlap`,
`TestSandCirclesDoNotConnect`, `TestSandSettlingWithTwoTools`, and
`TestSandCenterEaseOut`, and `TestSandCenterWobble` coverage.

### Default bounds

| Bound                             | Default                           |
| --------------------------------- | --------------------------------- |
| Model calls per run               | 32                                |
| Concurrent tools per run          | 4                                 |
| Background tools per session      | 4                                 |
| Active subagent tasks per session | 16                                |
| Per-model-request timeout         | 120 seconds                       |
| Per-tool-call timeout             | 60 seconds                        |
| File read / skill load            | 1 MiB each                        |
| Shell capture                     | 64 KiB each for stdout and stderr |
| Model output                      | 4,096 tokens                      |
| Provider retries                  | Disabled                          |

SDK zero limits select defaults; negative limits are invalid. CLI limits/timeouts
must be positive. These bounds are separate from workspace confinement and do not
provide automatic history compaction, OS resource limits, or forcibly cancelable
arbitrary Go code.

## Remaining unsupported capabilities

- Inter-agent steering, automatic retention policies, and aggregate cross-session
  resource scheduling. Background tools, child-agent tasks, and completion
  delivery are covered in [background work](../public/adk/03-reference/03-runtime/07-background-work.md).
- Automatic compaction, summarization, token-budget trimming, provider switching
  within a conversation, or automatic repair of signed reasoning after edits.
- Replacing existing message contents, in-memory revision histories, undo/redo,
  branching conversations, transcript import, or process-restart recovery.
- Streaming model output, multimodal input/output, hosted provider tools, and
  server-managed background or chained conversations.
- MCP integration, whole-ZenLoop sandbox launchers, non-Docker isolation backends,
  an application telemetry exporter, plugins and built-in file/shared-resource
  locking. Docker command isolation is implemented and explicitly opt-in; listing
  OT or MCP in the tech-stack roadmap does not mean those integrations exist.

## Scope and complexity audit

1. **Resolved: content replacement exceeded the required context operations.**
   Existing-message user-text/tool-result replacement is excluded and removed.
   Tests retain structural editing, callback sequencing, original-content
   preservation, and snapshot isolation. Appending new input remains supported.
2. **Resolved: repeated transcript snapshots and file opens.** Original payloads
   are recorded once; compact structural-edit records replace repeated windows.
   Recording precedes mutation, removing full-window rollback copies. One file
   remains open until `Session.Close`; disk I/O runs outside the agent state mutex.
3. **Resolved: avoidable validation/request copies.** Validation scans retained
   messages directly and shares its rules with cursor validation. Tool schemas
   are normalized once with exact JSON numbers, then copied as owned containers.
   The loop reuses its already-owned request under the model/counter read-only
   contract; public callback and inspection snapshots remain independently owned.
4. **Implemented: subagent runtime.** `AgentSnapshot.ParentID` identifies the
   direct parent and is empty for the root. Child creation, completion delivery,
   optional waits, and retained tasks are documented in
   [background work](../public/adk/03-reference/03-runtime/07-background-work.md).
5. **Resolved: counting fidelity and missing-count handling.** Preflight requests
   preserve complete native replay, unknown fields, exact numbers, and tool results.
   Missing, null, or negative native counts are errors; explicit zero is valid.
6. **Resolved: runtime and test failure paths.** Malformed assistant tool-result
   data is rejected before dispatch. Logging failures preserve completed model
   accounting and balanced events. Asynchronous test callbacks report errors
   without calling `FailNow`, which could otherwise strand completion and cleanup.
7. **Resolved: documentation drift.** Session/reasoning documents distinguish
   manual selection and inspection-only logging from automatic compaction and
   recoverable persistence. The subsequent phase 1 package cutover moved SDK
   imports under `/sdk`; it did not add compatibility forwarding packages.

Stable message IDs are editing handles, not revision IDs. The working list keeps
no edit-version tree. Tool-unit validation, immutable replay, snapshot ownership,
cancellation cleanup, and provider-specific options serve existing requirements
and should not be removed merely because they require supporting code. The linked
list/index and cursor helpers should be judged against supported operations and
measured cost, rather than replaced with a different abstraction speculatively.

The identified findings above are addressed without removing requested logging,
counting, or future-subagent scaffolding. Review coverage and measured results are
recorded in [Phase 1 review](phase1-review.md); they do not certify every
possible workload or live provider/model combination.

## Verification

Behavioral coverage uses scripted fake models and local HTTP endpoints through
the real adapters, with local file/process fixtures. On this audit, the following pass:

- `ZENLOOP_LIVE_TESTS=0 go test -race ./...`
- `go vet ./...`
- `ZENLOOP_LIVE_TESTS=0 go test -tags zenloop_all ./cmd/zenloop`
- `sh scripts/check-builds.sh` (provider isolation, CLI tag combinations, examples)

These checks establish local behavior/build coverage, not live API compatibility,
model quality, or a performance budget. Paid live tests were not run.

# Tech stack

- Golang
- Runtime-independent isolation helpers; Docker available as an optional adapter
- OT
- https://github.com/modelcontextprotocol/go-sdk

# Phase 3 (future)

- [ ] OS-enforced agent isolation through separate ZenLoop processes, with one
      shared OS access policy per process.
- [ ] Separately opt-in launch tool for independently configured/sandboxed instances;
      never automatically isolate or relaunch ZenLoop.
- [ ] Greenfield Bassfish for communication between agents and instances.
- [ ] Evaluate A2A for interoperability and Bassfish as a possible A2A-centric
      orchestrator. Protocol adoption remains open.

See [security and phase 3 notes](security-todo.md). Current design work stays
within a single ZenLoop process; these items are deferred.

### Execution isolation and structured results

Every tool requires an object output schema; the registry validates its structured
results. Command isolation is off by default. An explicitly configured backend
provides isolated shell and Python tools with a shared foreground host-tool bridge.
The shared SDK has no concrete adapter dependency. Docker is the only implemented
adapter, separately imported by Go consumers or compiled into the CLI with
`zenloop_sandbox_docker`. The standard CLI includes no isolation adapter;
`zenloop_all` enables model providers only. Adapter availability never activates
isolation. Docker's resource controls are backend-specific. Podman is an evaluated
future optional adapter; macOS App Sandbox requires helper feasibility research.
Neither is implemented or validated, and no universal runtime is recommended.
Future backends must enforce the shared isolation baseline without silent downgrades.
The agent loop and trusted Go tools remain in the host process. See
[the authoritative contract, defaults, examples, and limitations](../public/code/03-reference/03-tools/03-command-sandboxing.md).
