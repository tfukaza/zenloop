---
layout: ../../../layouts/Docs.astro
title: "Sessions, agents, definitions, and tasks"
---

# Sessions, agents, definitions, and tasks


## Example

Creates a real provider model, starts a task, and prints the answer. The function below accepts the caller’s context. Provider effort is configured beside the model ID, and the root definition is passed separately from session-wide configuration. Credentials default to `OPENAI_API_KEY`, read for each request. Set it before running; no keychain fallback is used.

```go
func example(ctx context.Context) error {
	client, err := openai.NewClient(openai.ClientConfig{})
	if err != nil {
		return err
	}
	clients, err := model.NewClientSet(map[string]model.Client{"openai": client})
	if err != nil {
		return err
	}
	m, err := clients.Select("openai", openai.ModelConfig{Model: "gpt-6.1-sol", ReasoningEffort: "high"})
	if err != nil {
		return err
	}

	root := &sdk.Agent{Clients: clients,
		Name: "assistant",
		Parameters: agentctx.AgentParameters{
			Model:        m,
			SystemPrompt: "Help the user with clear, practical answers.",
		},
	}
	session, err := sdk.NewSession(ctx, root, sdk.SessionConfig{})
	if err != nil {
		return err
	}
	defer session.Close(context.Background())
	err = session.Start("Suggest three steps for reviewing a small Go project.")
	if err != nil {
		return err
	}
	result, err := session.Wait(ctx)
	if err != nil {
		return err
	}
	fmt.Println(result.Text)

	return nil
}
```

<details>
<summary>Complete runnable program and setup</summary>

Run from the repository root. These examples use `gpt-6.1-sol` and make real provider requests; model output can vary. The complete program adds imports, Ctrl-C handling, bounded cleanup, and command-line error reporting.

```sh
go run ./examples/docs/first-agent
```

[Example source](https://github.com/tfukaza/zenloop/blob/main/examples/docs/first-agent/main.go)

```go
// Command first-agent demonstrates Zenloop with a real OpenAI model.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
)

func run() error {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	client, err := openai.NewClient(openai.ClientConfig{})
	if err != nil {
		return err
	}
	clients, err := model.NewClientSet(map[string]model.Client{"openai": client})
	if err != nil {
		return err
	}
	m, err := clients.Select("openai", openai.ModelConfig{Model: "gpt-6.1-sol", ReasoningEffort: "high"})
	if err != nil {
		return err
	}

	root := &sdk.Agent{Clients: clients,
		Name: "assistant",
		Parameters: agentctx.AgentParameters{
			Model:        m,
			SystemPrompt: "Help the user with clear, practical answers.",
		},
	}
	session, err := sdk.NewSession(ctx, root, sdk.SessionConfig{})
	if err != nil {
		return err
	}
	defer func() {
		cleanup, done := context.WithTimeout(context.Background(), 10*time.Second)
		defer done()
		if err := session.Close(cleanup); err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
	}()
	err = session.Start("Suggest three steps for reviewing a small Go project.")
	if err != nil {
		return err
	}
	result, err := session.Wait(ctx)
	if err != nil {
		return err
	}
	fmt.Println(result.Text)

	return nil
}
func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

```

</details>

NewSession snapshots an Agent recipe and creates an idle root conversation. Roots and children use the same Session API: Start admits work, Spawn prepares children, Wait returns an answer when the subtree settles, and Close shuts down the subtree. Start recursively starts prepared descendants; merely registering Subagents does not create conversations.

## Detailed contract and examples

## Session and agent design

Current task/turn terminology, queue scheduling, and configuration contracts are
specified in [runtime operations](/docs/sdk/configuration/). The queue and Task API
supersede this document's original task-admission and immediate-update design.


Status: initial session/agent refactor implemented 2026-10-30; SDK definition,
parameter, package boundaries, Go subagent declarations, and coding-harness
discovery updated 2026-10-31.
The contracts below describe the public API unless marked as future work.
Inspection-only disk transcripts, background tools, and subagent execution are implemented;
restartable session persistence, transcript recovery, and
plugin composition remain deferred.

## Purpose and current implementation

Zenloop is a lightweight, headless Go agent harness with explicit composition and
selective vendor compilation. The proof of concept supports model/tool loops,
skill discovery and loading, built-in host tools, and direct HTTP adapters for OpenAI, Anthropic,
Gemini, and Mercury.

`Session` owns one conversation and its execution state. Root and child sessions
share an internal runtime and resources. `Start` admits work without returning a
separate task handle; `Wait` returns the latest answer after subtree quiescence. Reusable definitions and typed callbacks are separate from runtime state.
The generic SDK lives under `/sdk`; `/code` owns coding configuration, YAML, and
file discovery. Go definition graphs and automatically loaded file definitions
support declaration, inspection, and asynchronous spawning. See
[background work](/docs/sdk/background/) for execution policies and completion delivery.

Goals that continue to apply:

- Keep the core small and independent of vendor SDKs and optional capabilities.
- Let applications select vendor adapters through imports; CLI builds select
  adapters through additive build tags.
- Use ordinary Go interfaces and contexts for composition and cancellation.
- Keep concurrent writes and shared-resource coordination application-owned.
  Do not introduce file locks, exclusive-write scheduling, or cross-agent locks.
- Start with an in-process backend. Work can outlive the initiating request,
  while the host process remains alive. Restart recovery is future work.

## Agreed ownership and naming

Use agent-oriented public terminology:

| Concept | Meaning and ownership |
|---|---|
| Internal runtime | Shared scheduling, filesystem, messaging resources, and work limits |
| `Agent` | Reusable recipe with name/description, parameters, selected tools/file skills, callbacks, and subagent definition references |
| `agentctx.AgentParameters` | Resolved model, static system prompt, limits, timeouts, and child-task lifetime; updates use the operation queue |
| `AgentCallbacks` | Explicit collection of optional, typed callback functions supplied when constructing an agent |
| `SystemPromptCallback` | Callback type that computes system guidance before a model call |
| `Session` | One stable identity owning its conversation history, resolved configuration, and execution state |
| `Task` | One asynchronous invocation of an agent in response to an incoming message |
| `TaskResult` | The outcome and statistics of one task |
| `Message` | A conversation entry with an explicit role |
| `SystemPrompt` | Computed system guidance for the next model request |
| `ModelCall` | One request to a model provider |

Prefer `Task` over the previously suggested public name `Execution`. Terms such as
job, worker, and executor can describe implementation machinery when useful.

### Session

- Creating a session requires exactly one root agent configuration up front.
- Root construction supplies a `*sdk.Agent`. Its parameters include the
  model, static system prompt, limits, and timeouts; selected tools/file skills
  callbacks, and subagent references are separate fields. Construction validates
  and snapshots the reachable definition graph once per unique source node; model/
  tool implementations and captured state retain shared ownership.
- Each running conversation is a `Session`, whether root or child. Related
  sessions share one internal runtime; unrelated roots have separate runtimes.
- `SessionConfig.WorkingDir` selects one existing directory shared by all session
  tools. An empty value resolves to the process directory at construction. The root
  runtime owns a path-based `workspace.FS` shared by descendants; it never changes process cwd.
- Root and child sessions expose the same methods. A child records its parent
  and keeps an independent conversation while sharing runtime resources.
- Session handles represent conversations rather than process-global state.
  Multiple independent conversation trees can coexist in one process.
- It exposes management operations for inspecting agents, starting work,
  requesting cancellation, and observing completion.
- It stays available between tasks so any conversation can accept follow-ups.
- Shutdown cancels work in the target subtree. Only root shutdown closes shared
  runtime resources; sibling sessions survive a child close.

### Agent

- Root agents and subagents use the same agent abstraction.
- Each agent owns an independent conversation, including tool results and opaque
  provider replay data. Session membership does not merge agent conversations.
- A child session records its parent relationship and shared runtime identity.
- Completing a successful task returns the agent to idle. Its identity and history
  remain available for another task.
- A model or tool implementation can be shared when its concurrency contract
  allows it; sharing an implementation does not share conversation state.
- Information passes between agents explicitly through messages or results.
  Optional broker messaging binds through `SessionConfig.Messaging` and delivers at task/turn boundaries.

### Task

- `Session.Start(message)` asynchronously admits an assignment and returns only
  an admission error. `Session.Wait` returns the latest answer after the subtree settles.
- Each follow-up starts a new task on the same agent and retained conversation.
- A task represents one invocation, which may include several model calls and tool
  batches before the agent finishes its response.
- Task completion and agent deletion are separate lifecycle events. A completed
  task remains completed when its agent starts another task.
- Canceling a caller's wait must not implicitly cancel the background work.
- Cancellation requested and work fully stopped are distinct conditions. A wait
  operation should let callers establish that cleanup and stopping have finished.

Session lifecycle events and agent conversation history serve separate purposes.
A session can report agent creation, task state, cancellation, and resource
cleanup while each agent retains its own model transcript.

## System prompts and incoming messages

Use `AgentParameters.SystemPrompt` for fixed guidance and an optional typed
system-prompt callback for dynamic guidance. Ordinary user messages are supplied
through `Start`; no ambiguous `Instructions` field remains.

### Agreed behavior

- When non-nil, the system-prompt callback runs before **every model call**,
  including calls after tool execution, and overrides static guidance. Empty
  output is intentional; errors propagate without fallback.
- A nil callback uses `AgentParameters.SystemPrompt`. Both sources provide
  system-level guidance for that model request.
- The argument to `Session.Start` is a **user-role message** appended to the
  agent's conversation before the task begins.
- On the first task, that argument is the initial user message. On later tasks it is
  a follow-up user message. It is never implicitly promoted to a system message.
- The current system prompt is supplied through the provider's appropriate
  system-instruction channel. Rebuilding it does not append another system
  message to the conversation on every model call.
- A mode or application-context change can affect the next model call. An
  in-flight provider request continues with the prompt it already received.
- Fixed text uses `Parameters.SystemPrompt`; a callback is optional.

### Preserved reasoning and dynamic prompts

Provider replay retains original signed reasoning blocks. This does not make
changes to the earlier request prefix safe: current Claude preserved-thinking
checks can bind a block to the system prompt, tool definitions and prior messages.
Changing a top-level system prompt through the per-call callback can invalidate
retained reasoning or produce a provider error. On affected models, applications
should keep the signed prefix stable. Appended provider-supported system updates
need provider-aware context management. The optional [compaction helper](/docs/sdk/context/)
uses an explicit, lossy reset boundary and rejects unsupported retained reasoning;
ordinary prompt callbacks do not repair signatures or discard replay automatically.

See [reasoning and provider options](/docs/sdk/models/) and
[Claude preserved thinking](https://platform.claude.com/docs/en/build-with-claude/preserved-thinking).

### Agreed callback design

Keep model/prompt/limit settings in `agentctx.AgentParameters`, name and description
on `Agent`, and optional behavior in `AgentCallbacks` with explicitly
typed fields. Tool and skill selections are separate definition fields.

Use the name **`SystemPromptCallback`** for the system-prompt callback type. Its
parameter and return types form the standardized callback contract. The callback
collection is also the discoverable list of supported extension points.

```go
type SystemPromptCallback func(ctx PromptContext) (string, error)
type SystemMetadataCallback func(ctx PromptContext) (string, error)

// Optional callbacks are selected explicitly; this shows the prompt portion.
callbacks := sdk.AgentCallbacks{
    SystemPrompt: func(ctx sdk.PromptContext) (string, error) {
        return "Review this project.", nil
    },
}

```

- Developers provide only the callbacks they need. The runtime checks optional
  fields for nil and applies the documented default behavior.
- The compiler rejects callbacks with mismatched input or output types. A struct
  method can be assigned directly when its signature matches the callback type.
- A large interface requiring every lifecycle hook is unnecessary for optional
  callbacks. Continue using small interfaces for interchangeable model and tool
  implementations.
- Custom behavior can live in an application-owned struct whose bound methods
  populate `AgentCallbacks`, or in functions and closures.
- A plugin registration/composition layer is future work if concrete needs arise.
  Prompt generation returns a value; lifecycle observation receives events. Any
  future plugin layer must define composition for these contracts separately.

### Callback context and custom application state

See [callback contracts](/docs/sdk/callbacks/) for the complete lifecycle, decision,
and preparation API. Every agent-runtime callback takes one context argument
embedding `context.Context`. Its
`Agent *agentctx.Agent` contains ID, name, description, resolved `Parameters`,
direct-child `Subagents` metadata, and `Session *agentctx.Session` with session ID
and working directory. These are
independently owned metadata/parameter snapshots, not management handles. Mutating
them does not change the runtime or later callbacks; the model implementation in
parameters remains shared. `PromptContext` additionally supplies `TaskID`, `Messages`, and
the one-based upcoming `ModelCall` index. Messages are cloned, including tool
arguments and results; opaque provider replay data remains shared and immutable.

`ModelCallContext` carries the scoped editor for `PrepareContext`;
`ModelRequestContext` carries the frozen request for `BeforeModel`;
`ContextEditContext` carries an idle editor; and `EventContext` carries `TaskID`
and the diagnostic `Event` payload. Event identity lives in the context rather
than being duplicated inside `Event`. Idle editing has no task identity.

Application-specific state, such as current mode, belongs in an application-defined
typed state object bound to the callbacks through a receiver or closure. The core
does not need built-in mode fields or a generic agent/session API for this initial
design. A framework-owned custom-state API remains a possible future extension.

For example, application code could supply a concurrency-safe mode reader:

```go
type ReviewBehavior struct {
    CurrentMode func() string // Application-owned, concurrency-safe reader.
}

func (b *ReviewBehavior) SystemPrompt(
    ctx PromptContext,
) (string, error) {
    return prompts.ForMode(b.CurrentMode()), nil
}

behavior := &ReviewBehavior{CurrentMode: app.CurrentMode}
callbacks := AgentCallbacks{
    SystemPrompt: behavior.SystemPrompt,
    // OnEvent is omitted.
}
```

The method value retains its receiver, allowing multiple callbacks on the same
behavior object to access the same application state. A closure can capture a
typed state store in the same way. Create independent state for independent
agents unless sharing is intentional.

The state owner provides synchronization for concurrent reads and updates, for
example with `sync.RWMutex` and a snapshot method. Copying a struct containing a
map or slice does not independently copy its underlying contents. Callback
invocation and state snapshotting must avoid exposing mutable runtime internals
or holding internal locks while invoking application code.

`context.Context` carries cancellation, deadlines, and request metadata.
`PromptContext` explicitly carries callback data. Keep long-lived agent state in
the state object rather than using `context.WithValue` as a general state bag.

### Prompt composition and defaults

The core assembles five sections in order: `<system-prompt>`, `<system-metadata>`,
`<tools>`, `<skills>`, and `<agent-identity>`. The final identity section is SDK-owned
and always names the immutable runtime agent ID; see [readable identities](/docs/sdk/resources/). All sections remain present when empty. Callback text
is verbatim section content; developers own nested markup. Automatically rendered
metadata, tool definitions, and skill descriptions are XML-escaped.

- A non-nil `SystemPrompt` callback runs before each model request and overrides
  static `Parameters.SystemPrompt`, including empty output. A nil callback uses
  the static field. YAML builders populate static text, not a generated callback.
- `SystemMetadata` runs after `SystemPrompt`. Nil selects the exported
  `DefaultSystemMetadata`, reading the name from `ctx.Agent.Name` and
  resolved working directory from `ctx.Agent.Session.WorkingDir`. Custom callbacks
  replace it or explicitly call the default to extend it; empty output suppresses
  metadata.
- `SessionConfig.WorkingDir` is resolved once at session creation; omission selects
  the process working directory then. Built-in tools receive the same filesystem
  through `tool.Context.Files`, without their own directory overrides.
- An internal per-turn metadata callback resolves `tool.Definition.DescriptionCallback`
  using independently owned agent snapshots with the current model, and rebuilds
  the tools/skills sections. The same resolved `model.ToolDefinition` slice feeds
  the provider roster; callbacks are not rerun for token counting. Nil description
  callbacks use static text; empty callback output replaces it; errors prevent generation.
- Tools render names, descriptions, and complete JSON argument schemas in
  registration order, while remaining in the provider-native tool API.
- `Agent.Skills` supplies selected `skill.Definition` metadata and
  relative or absolute `SKILL.md` paths. The SDK snapshots/validates this metadata
  without file reads and automatically registers `load_skill` for a nonempty list.
  The core renders names/descriptions only; full files load on demand through the
  runtime session's filesystem. Skills contain no code callbacks or
  in-memory instruction bodies.
- `codeyaml.LoadSession` discovers `.agent/skills/*/SKILL.md` beneath the working
  directory and resolves each file agent's selected names before SDK construction.
  The temporary discovery filesystem closes before returning; the runtime session
  owns a separate handle. `codeyaml.DiscoverSkills(ctx, files, roots)` remains available
  for custom explicit-directory discovery outside the SDK. Neither path searches
  ancestor or home directories automatically.
- Callback errors and cancellation prevent generation; no fallback is applied.
  Prompts remain separate from history, and agents remain retained on failure.
- Adapters map the complete `model.Request.SystemPrompt` to native system input:
  OpenAI `instructions`, Claude `system`, Gemini `system_instruction`, and
  Mercury system-role messages, never ordinary user conversation messages.

## Public API usage

`Agent` groups a reusable recipe; `NewSession` creates its runtime root.
Error handling is omitted here for brevity; production callers must handle errors.

```go
root := &sdk.Agent{
    Name: "reviewer",
    Description: "Reviews implementation and cancellation behavior.",
    Parameters: agentctx.AgentParameters{
        Model: claude,
        SystemPrompt: "Review the requested code carefully.",
    },
    Tools: tools,
    Skills: selectedSkills, // []skill.Definition; instructions remain in SKILL.md.
    Callbacks: sdk.AgentCallbacks{
        SystemPrompt: buildSystemPrompt, // Optional override of static guidance.
    },
}
session, _ := sdk.NewSession(backendCtx, root, sdk.SessionConfig{
    WorkingDir: projectDir,
})
defer session.Close(context.Background())

_ = session.Start("Review the executor implementation.")
agents := session.Agents()
tasks := session.Tasks() // Retained assignment records for detailed inspection.
result, err := session.Wait(waitCtx)
_ = session.Start("Explain the cancellation behavior.")
```

Canonical imports are `github.com/tfukaza/zenloop/sdk`, `/sdk/agentctx`,
`/sdk/model`, `/sdk/tool`, `/sdk/skill`, `/sdk/workspace`, and the selected adapter
under `/sdk/provider`. Tool transport values are `model.ToolDefinition`,
`model.ToolCall`, and `model.ToolResult`; executable definitions are `tool.Definition`.
Every model provides `ModelID() string` without I/O; provider wrappers forward it.
Definitions are assembled before session construction. Later changes to a source
recipe do not reconfigure an existing agent. Use `Session.Update` for persistent
partial changes or `AgentCallbacks.Configure` for per-turn overrides; see
[runtime configuration](/docs/sdk/configuration/). `Session.Name()`, `Session.Description()`,
`Session.Parameters()`, and `Session.Subagents()` expose resolved inspection values
and direct-child definition metadata.

The backend context controls the session's lifetime. An HTTP request or other
caller can use a different context to wait for a response. Ending that request
does not end the session or erase an agent.

`NewSession` returns the root conversation; `Spawn` returns child conversations. `Session.Agents()` returns roster
snapshots; `Session.Snapshot()`, `Session.History()`, and `Session.Tasks()` expose retained
state. `Task` exposes IDs, `Status`, `Cancel`, `Done`, and `Wait`.

`Session.Cancel()` permanently closes admission and requests cancellation.
`Session.Close(waitCtx)` also waits for all admitted work and callbacks to finish,
then closes owned transcript handles. Root shutdown also releases shared workspace resources. A wait timeout leaves resources
available to admitted work; call `Close` again to finish cleanup. Canceling the
backend context requests stopping, but explicit `Close` still owns cleanup.
`Session.Closed()` is independent of agent activity: an open session may have an idle or failed root.
Closing retains all records and does not delete generated files.

## Session filesystem and typed tool context

Tool authors implement typed `Run` methods on structs with metadata constants. Generated adapters implement `Execute(tool.Context, json.RawMessage) (json.RawMessage, error)` for the runtime.
The typed context embeds `context.Context` and supplies `CallID`, an owned
`Agent *agentctx.Agent` snapshot, and the shared session-owned `Files *workspace.FS`.
See [tool generation](/docs/sdk/tool-generation/) for authoring and build conventions. Tools must not close the shared filesystem.
The canonical metadata types live in `agentctx`; there are no root-package aliases.

`workspace.FS` exposes read-only regular-file opens, bounded UTF-8 text reads,
UTF-8 writes, sorted directory reads, its selected working directory, and closure.
Relative paths use the selected working directory; absolute paths, `..`, and symlinks follow ordinary OS resolution. The directory is a pathname rather than a retained root handle. Returned open files remain caller-owned and valid after FS closure.

- File tools and skill operations use the process's access permissions. Whole-process restrictions belong to the deployment environment.
- Text operations require regular files. Unix FIFO opens are nonblocking; file
  type is verified before truncation. New writes use 0644 subject to umask and
  existing modes survive replacement. Parent directories must exist.
- Reads default to 1 MiB and validate UTF-8. Cancellation checks occur around I/O;
  arbitrary filesystem I/O remains cooperative. Writes can have partial effects
  and are not atomic, locked, or ordered across agents.
- `bash` grants host access. SDK callers explicitly supply it; the coding
  harness enables it in its built-in baseline. It starts in the session directory,
  accepts no model-supplied `cwd`, and retains host permissions. Host environment
  inheritance uses the process environment; see [credential and shell configuration](/docs/harness/deployment/).
  The filesystem helper does not enforce containment. Command isolation is off by default; the pluggable executor
  has no concrete adapter dependency. Docker is an optional imported adapter or
  explicitly tagged CLI build; the standard CLI includes none. Zenloop itself
  stays in the host process. See [execution isolation](/docs/harness/sandbox/).
- Go `SessionConfig.WorkingDir` and CLI `--cwd` configure the session directory;
  `working_dir` is not a file setting. Harness configuration and discovery remain
  within that directory. Transcript destinations are host configuration and may
  live outside it. `codeyaml.LoadSession` closes its temporary discovery handle on
  every path; `sdk.NewSession` owns the separate runtime handle. Construction
  failures close any opened runtime root handle.

## Go subagent definitions and inspection

`Agent.Subagents` is a list of references to available Go definitions.
Self-references, indirect cycles, and definitions shared by several parents are
allowed. Session construction prepares each unique definition once; it preserves
source graph identity without retaining mutable source nodes. Every reachable
node is validated for its model, limits, tool schemas, and file-skill metadata.
A child requires its own model binding; parent-model inheritance is not added.

Each definition appearing as a child needs a nonblank name and description.
Nil edges and duplicate sibling names are rejected, including repeated references
to the same child. Names are case-sensitive and may recur in separate branches.
Root metadata stays optional unless the root itself appears as a child.

Tool-definition metadata is evaluated to compile schemas. Preparation does not
execute tools, call behavior callbacks or models, read skill bodies, or create
runtime children. Invalid graphs return `ConfigError`; cancellation during
preparation preserves its error identity and releases session-owned resources.

`Session.Subagents()`, `AgentSnapshot.Subagents`, and tool/callback
`agentctx.Agent.Subagents` return direct-child names/descriptions in declaration
order. Each view owns its slice. It contains no child runtime IDs and does not
expand recursive graphs. `Session.Agents()` still lists only actual runtime
instances, including retained children. The asynchronous `spawn_agent` tool is
advertised when children are available, without adding another system-prompt
section. See [background work](/docs/sdk/background/).

Source edits after construction do not reconfigure prepared definitions. Captured
callback state and model/tool implementations still follow their existing shared
ownership contracts; no implicit cloning or factory system is introduced.

## Coding-harness configuration

`codeyaml.LoadSession(ctx, codeyaml.SessionConfig{...})` automatically loads the fixed
`.agent/config.yaml`, direct `.agent/subagent/*.md`, and
`.agent/skills/*/SKILL.md` paths beneath `WorkingDir`. There is no ancestor or
home-directory search and no alternate root-config or agent-directory option.
The SDK itself remains independent of YAML, discovery, and provider adapters.

The root document separates construction-time `session`, inherited `defaults`, and
root-agent `root` settings. Root-only Go/CLI overrides apply afterward; file children overlay the defaults independently,
not their parent's settings or root flags. Model/limit fields merge individually;
lists replace and `[]` clears. Child names and descriptions must be explicit.
Their nonblank Markdown bodies replace the baseline prompt; blank bodies inherit it.
Missing config retains the standard read/write/shell tools and execution bounds,
without inventing a model ID.

Named child references resolve only to file definitions; Go definitions use direct
pointers. Shared definitions and cycles remain valid. All discovered syntax,
settings, and names are validated before model binding. Registered catalogs bind
definitions, while capability selections determine what each agent can invoke. This creates definitions, not runtime child agents or
roster entries. SDK construction advertises spawning from those prepared
definitions; child instances are created only when requested.

The file-independent `code.BindSession` API binds model selections using compiled
adapters or host resolvers. `code/yaml` is an optional explicit adapter; see
[configuration APIs](/docs/harness/embedding/).
`Model` optionally overrides only the root with an upfront Go model;
`ResolveModel` optionally customizes binding for other selected definitions.
`LoadSession` returns editable `sdk.SessionConfig`; applications may set callbacks
before calling `sdk.NewSession`. Use `codeyaml.SessionConfig.Subagents` for compiled
helpers that should survive explicit `codeyaml.ReloadSession` calls. Reloading applies
validated file selections and supplied host overrides, preserves Go callbacks,
and leaves active configuration intact on failure. There is no file watcher.
A callback still takes precedence over resolved static prompt text. See
[phase 3](https://github.com/tfukaza/zenloop/blob/main/docs/archive/agent-definition-plan/03-harness-discovery.md) for examples.

## Subagent execution and retention

### Asynchronous subagents

- Host `Session.Spawn` prepares idle child sessions and stores their instructions.
  Recursive `Start` launches prepared descendants and holds each parent until its
  participating children terminate. The model-facing `spawn_agent` tool creates
  and starts a child immediately and returns child and task IDs.
- Children have independent histories, captured configuration, and retained tasks.
- Parent completion does not cancel session-lifetime children. Task-lifetime children
  stop when their launching task ends. Session shutdown cancels and joins all work.
- Completion results enter the direct parent's history once at a safe boundary.
  An idle parent continues automatically unless explicitly canceled or failed.
- Temporary reminders list directly invoked active work, excluding completed work
  and work invoked by descendants. Wait/list/cancel tools are optional and bundled
  by `builtin.BackgroundTools()`.
- General inter-agent steering, durable restoration, and OS isolation
  remain separate refinements. See [background work](/docs/sdk/background/).

### Retention and deletion

- Root agents and subagents are retained by default after they finish work.
- Idle agents retain their identity, conversation, results, and artifact references
  so they can be inspected and invoked again.
- Canceling work does not automatically delete the agent or discard its history.
- The roster should support retained idle agents as well as currently running
  agents; an active-agent view is a filter over that roster.
- `Session.Delete(ctx)` explicitly deletes an agent and its descendants;
  `DeleteOnTaskEnd` opts into deletion after any terminal task outcome.
  See [agent lifetime](/docs/sdk/lifecycle/) for cleanup and handle contracts.
- Generated workspace files have a separate lifecycle from agent records.
- The initial implementation retains state in RAM. Disk persistence,
  restart recovery, expiration policies, archival, and persisted deletion are
  future to-dos.

An idle agent starting another task is different from recovering an interrupted
task after a process restart. The latter requires additional persistence and
side-effect recovery design.

## Refactor outline and validation targets

The original session refactor established the following sequence; the later
phase 1 definition/package cutover preserves these lifecycle behaviors:

1. Move conversation and per-agent execution state from the current `Session`
   into the stateful `Session`; separate resolved parameters and runtime state from
   the optional `AgentCallbacks` collection.
2. Introduce the session container with one root agent and management snapshots.
3. Add asynchronous `Start` and a task handle, with backend-owned lifetime and
   cancellation/wait behavior.
4. Replace `Instructions` with the per-model-call system-prompt builder and update
   provider-neutral requests, adapters, CLI composition, and examples.
5. Preserve vendor isolation, existing tool concurrency, and skill-loading behavior;
   document the future subagent and retention contracts without implementing them.

Validation should cover:

- Independent agent histories and stable identity across follow-up tasks.
- Exactly one root agent created with each session.
- Compile-time callback signature compatibility, including bound struct methods;
  incompatible input and return types must fail compilation.
- Omitted callbacks applying documented defaults, without requiring no-op methods.
- Prompt callback evaluation before every model call, including after tools.
- Current configuration and application-state snapshots being available to the
  callback; mode changes affecting the next model call without a data race.
- User-role insertion exactly once per accepted `Start` call.
- Updated system prompts without accumulating system messages in history.
- Callback errors/cancellation without issuing a provider request.
- Prompt behavior through the provider adapters, including native replay retention.
- Prompt return from `Start`, concurrent status/roster queries, and task results.
- Wait cancellation leaving background work running; session shutdown propagating
  to owned work and allowing callers to wait for stopping and cleanup.
- Idle agents remaining inspectable after successful completion.
- Race checks and vendor-specific compilation continuing to pass.

Subagent coverage also verifies that a session-lifetime child continues after its
parent's task finishes, that both remain in the roster, and that session-wide
shutdown reaches every active agent.

## Implementation decisions and remaining work

- Constructor packaging is `sdk.NewSession(backendCtx, rootDefinition, sdk.SessionConfig{...})`.
  A model is required; nil backend contexts are rejected. Each session creates
  exactly one root with a stable random identity. Task identities are independent.
- Limits and timeouts are per agent. Zero selects defaults (32 model calls,
  4 concurrent tools, 120-second model timeout, 60-second tool timeout).
  Harness file definitions inherit the shared `.agent/config.yaml` baseline;
  SDK callers supply per-definition parameters explicitly. Aggregate resource
  admission caps use session WorkLimits, defaulting to four background tools and
  sixteen active subagent tasks.
- Overlapping starts return `ErrBusy`; queued submissions provide explicit steering through Session.Submit.
  Admission failures do not append a user message or allocate a task.
- Successful tasks return their agent to idle. Explicit cancellation suppresses
  automatic continuation; a new explicit start can resume after history validation.
  Failed tasks remain inspectable and reject subsequent starts with `ErrAgentFailed`.
  Partial histories require explicit repair; no automatic retries or rollback.
- `Task.Cancel` affects one task; session cancellation affects all owned work and
  closes admission (`ErrSessionClosed`). Wait contexts affect waiting only.
  Cancellation is cooperative. A successful result that already completed can
  win a concurrent cancellation request; canceling a completed task changes nothing.
- Task states are running/completed/failed/canceled. Agent states are
  idle/running/failed. A provider timeout fails the task; backend/task cancellation
  reports canceled. `Session.WaitIdle` includes all current background work and
  runnable continuations without canceling them.
- Events include session/agent/task identity, serialize per agent, and execute
  outside state locks. `TaskEnd` can inspect final history while the agent remains
  busy. `Wait`/`Done` finish after event observation and cleanup. Callbacks must
  not panic or wait on the task they are executing within.
- During a task, `History` returns the current committed working transcript. Prompt callbacks
  receive the current in-progress conversation snapshot. Completed and failed
  tasks publish their full transcript, including the incoming user message.
- Custom application state stays application-owned. Prompt composition is explicit;
  resolved prompts are not persisted for diagnostics in this implementation.
- Idle agent/task retention is in RAM; optional disk transcripts support inspection
  without session restoration. Deletion, archive management, restart recovery,
  inter-agent steering, automatic retention policies, and plugin composition remain future work.
- The prototype APIs and `--instructions` flag were replaced without compatibility
  aliases. Examples, tests, and README use the new contracts.

## Research and reading

These references informed the design; Zenloop does not need to adopt their engines
or reproduce all their behavior.

- [Claude multiagent orchestration](https://platform.claude.com/docs/en/managed-agents/multiagent-orchestration):
  session grouping with isolated per-agent conversation histories.
- [Claude session operations](https://platform.claude.com/docs/en/managed-agents/session-operations):
  distinctions between running, idle, archival, and deletion.
- [Claude SDK system prompts](https://code.claude.com/docs/en/agent-sdk/modifying-system-prompts):
  explicit separation of system guidance and task input.
- [Google ADK conversational context](https://adk.dev/sessions/):
  an alternative meaning of Session, emphasizing the need to document ownership.
- [GitHub Actions concepts](https://docs.github.com/en/actions/get-started/understand-github-actions)
  and [runner implementation](https://github.com/actions/runner/blob/main/src/Runner.Worker/JobRunner.cs):
  management of work separately from the worker executing it, plus finalization.
- [GitHub container lifecycle implementation](https://github.com/actions/runner/blob/main/src/Runner.Worker/ContainerOperationProvider.cs):
  explicit ownership and cleanup of resources created during work.
- [Temporal child workflows](https://docs.temporal.io/child-workflows)
  and [Go examples](https://docs.temporal.io/develop/go/workflows/child-workflows):
  child identity, asynchronous start handles, independent results, and parent-close
  policies.
- [Temporal message passing](https://docs.temporal.io/develop/go/workflows/message-passing):
  inspecting state and controlling ongoing work through separate operations.
- [Kubernetes Jobs](https://kubernetes.io/docs/concepts/workloads/controllers/job/):
  separation of logical work from execution resources, including the distinction
  between requesting termination and all resources having stopped.
- [Go optional callback example: `httptrace.ClientTrace`](https://pkg.go.dev/net/http/httptrace#ClientTrace):
  a struct containing an explicit collection of optional typed function fields.
- [Go function assignability](https://go.dev/ref/spec#Assignability):
  compile-time enforcement of callback signatures.
- [Go interfaces and embedding](https://go.dev/doc/effective_go#interfaces_and_types):
  behavior contracts and composition without subclassing.
- [Go context values](https://pkg.go.dev/context#WithValue)
  and [reader/writer synchronization](https://pkg.go.dev/sync#RWMutex):
  request context versus application state and safe concurrent state access.


## Editable context windows

Agents now retain a private doubly linked message list and an ID lookup. There
are no revisions or retained edit versions. `ContextWindow` returns an owned
snapshot. `EditContext` reserves idle editing; scoped editors provide ID-based
selection, movement, insertion, removal, and complete tool-unit helpers. Existing
message contents cannot be replaced. Successful operations survive subsequent
callback errors. Invalid idle contents can be repaired before `Start`;
provider-signed prefixes may still reject otherwise structurally valid edits.

Each model call runs `PrepareContext`, then `SystemPrompt` and `SystemMetadata`,
resolves tool descriptions and rerenders tools/skills through the internal metadata
callback, composes the five sections, freezes a `PreparedRequest`, and invokes `BeforeModel`. Request-only system notices are
trailing user input and never enter working history. Counts belong to frozen
requests and are cached on demand; unknown and zero remain distinct. OpenAI and
Claude implement native preflight counting, while Gemini Interactions retains
reported usage and rejects unsupported preflight counting.

Optional `TranscriptDir` writes inspection logs without retaining removed content
in RAM. Logs write each provider-neutral original once and structural edits as IDs
and anchors, not repeated windows, native replay, or temporary notices. Writes
buffer records before mutation and occur outside the agent state mutex. The bounded
16 KiB buffer flushes when full, at task and explicit-edit completion, before delivery
acknowledgment, and on close. A boundary flush error preserves accepted memory changes
and fails subsequent work. `Session.Close` joins owned work, flushes, and closes the
file even if flushing fails. Archive reloading, restart recovery, and additional native counting support
remain future work.

Tool definitions require object output schemas. Structured results, partial errors,
and opt-in command isolation with pluggable backends follow [the tool and sandbox contract](/docs/harness/sandbox/).

## Optional context management

The [compaction implementation](/docs/sdk/context/) extends this design with a generic
`ManageContext` callback after request composition and before `BeforeModel`, plus
atomic `ContextEditor.Replace` and fresh editor snapshots. Policy and logging live
in an optional package; the core assigns no compaction behavior.

## Session shutdown and progress observation

The root and child agents share `DeleteOnTaskEnd`. Deleting the root closes
session admission and starts shared cleanup; deleting only a child leaves the
session alive. `Session.WaitClosed` and `Done` observe completed shutdown. `WaitIdle`
observes current work settling while a retained root remains available. `Close`
requests shutdown and joins the same cleanup; `Cancel` requests it without
waiting. Wait-context cancellation affects only that waiter.

Progress uses the optional `OnEvent` callback, including `TurnEnd` after a started
model call and its foreground tool results. A background launch can finish its
turn before actual execution finishes (`WorkEnd`). Task-end events and results
remain distinct from session shutdown. The SDK and coding harness install no
progress observers by default. See [callback contracts](/docs/sdk/callbacks/) and
[agent lifetime](/docs/sdk/lifecycle/) for the current boundaries.


## API reference

[Exported types, fields, functions, and methods](/docs/reference/sdk/).


## Continue reading

- [Your first SDK agent](/docs/sdk/first-agent/)
- [Define and add tools](/docs/sdk/tool-assistant/)
- [Build a team of agents](/docs/sdk/agent-team/)
- [Lifecycle, scheduling, and cancellation](/docs/sdk/lifecycle/)
- [Models and provider adapters](/docs/sdk/models/)
- [Messages, history, and transcripts](/docs/sdk/history/)
- [Tools and execution](/docs/sdk/tools/)
- [Tool authoring and generation](/docs/sdk/tool-generation/)
- [Skills](/docs/sdk/skills/)
- [Subagents and retained work](/docs/sdk/subagents/)
- [Background work](/docs/sdk/background/)
- [Callbacks and events](/docs/sdk/callbacks/)
- [Runtime configuration and capability policy](/docs/sdk/configuration/)
- [Context management and compaction](/docs/sdk/context/)
- [Structured results](/docs/sdk/results/)
- [Workspaces, identities, and credentials](/docs/sdk/resources/)
- [Messaging interfaces and delivery](/docs/sdk/messaging/)
- [SDK package and API index](/docs/sdk/api/)

