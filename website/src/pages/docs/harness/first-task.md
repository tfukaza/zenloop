---
layout: ../../../layouts/Docs.astro
title: "Run your first coding task"
---

# Run your first coding task


## Example

Binds typed harness configuration to a real model and constructs an SDK session. The function below accepts the caller’s context. Provider effort is configured beside the model ID, and the root definition is passed separately from session-wide configuration. Credentials default to `OPENAI_API_KEY`, read for each request. Set it before running; no keychain fallback is used.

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

	setup, err := code.BindSession(ctx, code.Config{}, code.Bindings{Model: m, Clients: clients})
	if err != nil {
		return err
	}
	session, err := sdk.NewSession(ctx, setup.Root, setup.Config)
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
go run ./examples/docs/harness
```

[Example source](https://github.com/tfukaza/zenloop/blob/main/examples/docs/harness/main.go)

```go
// Command harness demonstrates Zenloop with a real OpenAI model.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"time"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/sdk"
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

	setup, err := code.BindSession(ctx, code.Config{}, code.Bindings{Model: m, Clients: clients})
	if err != nil {
		return err
	}
	session, err := sdk.NewSession(ctx, setup.Root, setup.Config)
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

Build from the repository root with go build -o bin/zlc ./code/cli, list providers with bin/zlc providers, then configure authentication and an explicit model ID. Start with a read-only task and inspect the output before enabling editing or shell tools. The CLI adds file discovery and coding defaults to the SDK runtime.

## Detailed contract and examples

## Usage reference

The lightweight agent harness for efficiency and precise control.

Focuses on the essentials like tool call and subagents while cutting fat (voice, streaming, etc.)

Agent retention, wake-up, and deletion: [Agent lifetime](/docs/sdk/lifecycle/).

Planned web console: [Phases, SDK APIs, backend, and SolidJS UI](https://github.com/tfukaza/zenloop/blob/main/docs/web-ui-plan/README.md).

Session and agent architecture: [Sessions, agents, tasks, and dynamic system prompts](/docs/sdk/runtime/).

## Prototype

Zenloop provides a Go library and a headless CLI with OpenAI, Claude, Gemini, and Mercury
adapters, custom tools, concurrent tool calls, and on-demand Agent Skills loading.
The editable working conversation stays in memory; optional transcript logs retain
original messages on disk. [Context compaction](/docs/sdk/context/) is off by default
in the SDK and on by default in the coding harness, triggering above 80% of the
model's usable input window through a replaceable helper. Restart recovery and streaming remain
unsupported. Subagents have independent histories and retained tasks, and tools
can run in the background with automatic completion delivery. The coding harness automatically loads
its `.agent/` configuration and named file definitions.

Agents can opt into [structured results](/docs/sdk/results/) with an
output schema. They submit validated JSON through `submit_result`; ordinary
agents continue to return text.

Requires Go 1.26+; the shell tool supports Linux and macOS.

### Build the CLI

```sh
mkdir -p bin
go build -o bin/zlc ./code/cli
## Optional restricted vendor builds:
go build -tags zenloop_openai -o bin/zlc ./code/cli
## Other choices: zenloop_anthropic, zenloop_google, zenloop_inception, zenloop_all
go build -tags 'zenloop_openai,zenloop_anthropic' -o bin/zlc ./code/cli
bin/zlc providers
```

For macOS keychain access across local rebuilds, use the
[signed build and authorization setup](/docs/harness/deployment/#macos-application-identity-and-updates).

An untagged build includes all four providers. Vendor tags are additive and
restrict the executable to the selected providers. Only providers selected by the resolved definition graph
are constructed when running. Library consumers select vendors by importing
their adapter packages; build tags are unnecessary for library use. The core
and adapters use Go’s standard HTTP and JSON libraries, with no vendor SDK dependencies.
Only imported adapters are compiled into a library application.

The SDK's shared isolation helpers and the standard CLI have no concrete runtime
adapter by default. The optional Docker adapter is imported from
`sdk/tool/sandbox/docker` in Go applications. To compile it into the CLI, use
`go build -tags zenloop_sandbox_docker -o bin/zlc ./code/cli`; combine that
tag with any provider tags as needed. `zenloop_all` enables providers only.
Compilation does not activate isolation: sessions must explicitly select
`--sandbox docker`. No runtime is detected or installed automatically. See
[execution adapters and their guarantees](/docs/harness/sandbox/).

The remaining runtime dependencies are the YAML organization's maintained parser,
JSON Schema validation, and the Go project's `x/text` package. See the
[CPU, memory, and dependency review](https://github.com/tfukaza/zenloop/blob/main/docs/archive/efficiency-dependency-review.md) for
their rationale, measured optimizations, and resource limits.

### Preview the logo

```sh
bin/zlc banner
bin/zlc banner --interactive
```

The standalone logo preview simulates a bed of pale sand. A small invisible
sphere traces slightly imperfect concentric circles, pushing sand into raised
banks. Each circle starts quickly and slows to a stop; the next begins while its
predecessor is nearly finished. A broad rectangular rake gently wobbles as it eases across the center
and leaves a mostly level strip with rough edges. The letters of `ZENLOOP` then
land one at a time, each with a tiny airborne sand puff. Playback takes about seven seconds, then exits.

With `--interactive`, the preview opens a flat sand canvas instead. Hold the left
mouse button and drag to draw grooves, or move the invisible sphere with the
arrow keys. Releasing the mouse lifts the sphere between strokes. Press `q` or
Ctrl-C to exit. This mode requires terminal input and color terminal output on
Linux or macOS, uses the same 19-row canvas, and restores terminal input, mouse
tracking, cursor visibility, and the original screen on exit. Mouse input uses
[xterm SGR tracking](https://invisible-island.net/xterm/ctlseqs/ctlseqs.html#h2-Mouse-Tracking).

Each character contains a 4-by-4 grid of sand columns. Contact moves volume
outward, and seeded downhill transfers settle steep piles into neighboring
columns. Sand volume is conserved across the bed and airborne grains, including
offscreen material. Lighting follows the resulting height gradients. The glyph
matcher fits foreground/background grays to full-cell
[Unicode Block Elements](https://www.unicode.org/Public/18.0.0/charts/nameslist/2580/),
while sparse ASCII grains texture low-contrast areas. Resting texture stays
stable. The palette remains light gray (220–252), with black lettering.

Every invocation gets a fresh seed. The simulation, rendering, and static-output
paths are reproducible for a fixed seed in tests; rendering never advances the
physics random stream. Terminal pixel dimensions determine cell aspect when
available, otherwise 1:2. The underlying height-field model follows the general
[sphere displacement and settling approach](https://www.cs.purdue.edu/cgvlab/www/resources/papers/Benes-2006-Granular_material_interactive_manipulation_Touching_sand_with_ha.pdf).

On Linux and macOS, terminal dimensions are read once per invocation. The banner
uses up to 19 rows, reserving a row below it in short terminals. Color and animation
require a true-color terminal with `TERM` set to something other than `dumb` and
`NO_COLOR` absent. Missing/`dumb` `TERM` or a set `NO_COLOR` keep terminal sizing
but run the simulation without delays and print only its finished state,
using block density to approximate brightness. Redirected output and other operating
systems use an uncolored 80-column by 19-row fallback. Very narrow terminals reduce wordmark
spacing, clipping only when even `ZENLOOP` cannot fit. No credentials are needed.
Bare `zenloop` continues to show usage; agent tasks do not display the banner.

### Task a prompt

Set a provider environment variable such as `OPENAI_API_KEY`, or explicitly
configure an optional keychain source. Named clients in `.agent/config.yaml`
select direct credentials or a gateway. Environment credentials never fall back
to a keychain. Go clients also support credential and request-authentication
callbacks. Command helpers, direct key files, and automatic `.env` loading are
unsupported. Model IDs remain explicit. See [credentials and CI/CD](/docs/harness/deployment/).
`zlc auth status --json --cwd PATH` inspects environment presence, selected
keychain metadata, and source configuration
without retrieving keys or contacting endpoints.

```sh
bin/zlc --client openai --model gpt-6.1-sol \
  --tool read --prompt 'Read README.md and summarize this project.' --verbose
printf 'Explain how the test suite is organized.\n' | \
  bin/zlc --client openai --model gpt-6.1-sol --json
```

The executable is `zlc` and currently supports headless tasks only. Supply `-p`
(or `--prompt`) to run a task directly, or pipe the task on stdin. An explicit
prompt takes precedence over stdin. Empty tasks and positional task text are
rejected. With no arguments and terminal stdin, `zlc` prints help.

```sh
bin/zlc -p 'Fix the failing tests.' --client openai --model gpt-6.1-sol
printf 'Review this project.\n' | bin/zlc --json
```

The base coding instructions are the seven-line `code.DefaultSystemPrompt`.
Project `system_prompt` settings and `--system-prompt` replace those base
instructions; existing tool and skill guidance is composed as usual.

The provider is inferred when exactly one is compiled in. Use `zlc --help` for
limits, timeouts, endpoint overrides, and `--system-prompt`. Text/JSON results
go to stdout; activity and errors go to stderr. Failed JSON tasks include an
`error` field and partial statistics, and exit with status 1.

The coding harness enables `read`, `write`, `edit`, `bash`, `search`, and `glob` by
default. Configuration or repeated root `--tool` flags replace that list; use
`--tool=''` to clear it. Each session selects a working directory using `--cwd`, defaulting to the process's current directory at construction. File tools and skills accept absolute paths and paths relative to that directory, including `..` and symlinks leading elsewhere. Access follows the Zenloop process's OS permissions; deploy the whole process in a container or externally restricted environment when isolation is needed. Text resources must be regular files; Unix named pipes are rejected without waiting for a peer.

`read` returns numbered text and supports inclusive `start_line`/`end_line`
ranges, with a default 2,000-line page. `search` returns matching lines, matching paths, or per-file matching-line counts;
`glob` finds paths, including with `**` patterns. Search includes hidden and
ignored files and `.git` metadata, follows symlinks with ancestor-cycle detection, and requires no external search program.
See [coding tool inputs, limits, and migration](/docs/sdk/tools/).

The shell starts in the session directory and runs through `bash --noprofile --norc -c`, inheriting the process environment and permissions. No per-call `cwd` argument is accepted. Cancellation kills its process group. `--shell-env` and Go shell environment allowlists have been removed. Command isolation remains optional: the separately imported or compiled Docker adapter isolates individual command tools. Explicitly exposed host tools still run with the Zenloop process's access, even when called from a tool container. Zenloop does not launch or enforce whole-process isolation. See [execution isolation and structured results](/docs/harness/sandbox/).

### Embed the library

```go
client, err := openai.NewClient(openai.ClientConfig{})
if err != nil {
    return err
}
m, err := client.BindModel(openai.ModelConfig{Model: "gpt-6.1-sol", ReasoningEffort: "high"})
if err != nil {
    return err
}
root := &sdk.Agent{
    Name: "reviewer",
    Description: "Reviews and explains code changes.",
    Parameters: agentctx.AgentParameters{
        Model: m,
        SystemPrompt: "Help with the user's task.",
        MaxConcurrentTools: 4,
    },
    Tools: []tool.Tool{builtin.ReadFile{}, builtin.WriteFile{}, builtin.Shell{}},
}
session, err := sdk.NewSession(backendCtx, root, sdk.SessionConfig{
    WorkingDir: workingDir,
})
if err != nil {
    return err
}
defer session.Close(context.Background())
err = session.Start("Inspect this project.") // Appends a user message.
if err != nil {
    return err
}
result, err := session.Wait(requestCtx) // Canceling requestCtx cancels only this wait.
history := session.History()
// After completion, session.Start("Follow-up") reuses the root's history.
```

Import `github.com/tfukaza/zenloop/sdk`, `github.com/tfukaza/zenloop/sdk/agentctx`,
`github.com/tfukaza/zenloop/sdk/tool`,
`github.com/tfukaza/zenloop/sdk/tool/builtin`, and only the adapter you need:
`github.com/tfukaza/zenloop/sdk/provider/openai`, `/anthropic`, `/google`, or `/inception`.
Runnable single-vendor examples are in `examples/`; set `ZENLOOP_MODEL` and the matching provider environment variable, then pipe a prompt to `go run ./examples/openai` (or another
vendor's example).

Adapters call OpenAI Responses, Anthropic Messages, Gemini Interactions, and
Mercury Chat Completions directly through Go's `net/http` and `encoding/json`.
They retain native reasoning/continuation data in memory, perform no automatic
retries, and use client-managed history. OpenAI and Gemini use `store=false`.
`ClientConfig` owns the endpoint, HTTP client, and typed
`provider.ConnectionConfig`. `ModelConfig` owns the model ID, output limit,
context metadata, and typed in-memory options. Register clients with
`model.NewClientSet` and select models by name; see
[advanced authentication](/docs/advanced/authentication/). See [provider configuration and reasoning
replay](/docs/sdk/models/) for controls, diagnostics, and token accounting.
OpenAI and Mercury base URLs include `/v1`; Anthropic and Gemini use service roots.
HTTP failures expose `*provider.APIError` through `errors.As`; transport and
cancellation errors preserve their original identities. Vendor SDK error types
are no longer returned. Proxy requests reject redirects. Direct-request redirects must stay on the configured scheme and host/port
so credentials and conversation bodies cannot follow an endpoint redirect to
another origin. Custom clients retain their transport, timeout, and additional
redirect restrictions.

### Tasks, turns, and queued operations

A **turn** is one LLM call, its response, and its complete requested tool batch.
A **task** is a series of turns until the agent declares completion, failure, or
cancellation. `Session.Start` returns only an admission error; `Session.Wait` returns the latest
answer after the subtree settles. `Session.Tasks` lists retained assignments.

Use `Session.Submit` to enqueue input while busy. Urgent messages enter between
turns. Configuration updates also default to the next turn boundary; explicit
normal-priority operations wait for a completion attempt. Configuration-only
updates on an idle agent apply without inference. Messages and background
completions may independently wake an idle agent. `Session.Update` and `codeyaml.ReloadSession` return operation handles; waiting for
application is separate from waiting for the consuming task to finish.
See [runtime operations and configuration](/docs/sdk/configuration/).

### Session lifetime and progress

A task is one request, and a turn is one model call plus its foreground tool batch.
Use `session.Wait(ctx)` for the answer, `session.WaitIdle(ctx)` for current work to
settle, and `session.WaitClosed(ctx)` for shutdown. `session.Done()` closes after the
same cleanup boundary. An idle retained root keeps the session alive; a root with
`DeleteOnTaskEnd: true` shuts the session down after its task ends. Child deletion
alone does not end the session.

`session.Cancel()` requests shutdown without waiting, including from a callback.
`session.Close(ctx)` requests shutdown and joins cleanup. Backend cancellation
also starts cleanup. Waiter cancellation does not stop work. See [agent lifetime](/docs/sdk/lifecycle/).

For UI progress, explicitly register `OnEvent` and observe model, tool, work,
`TurnEnd`, and `TaskEnd` events. Progress hooks are nil by default in the SDK and
coding harness. See [callback contracts](/docs/sdk/callbacks/) for ordering and [the
persistent-host example](https://github.com/tfukaza/zenloop/blob/main/examples/docs/progress/main.go) for a real-model program.

### Background work

Wrap tools with `tool.WithExecution` to select foreground-only, background-only,
or model-choice execution. `builtin.BackgroundTools()` bundles optional wait,
list, and cancellation controls. Declared subagents expose asynchronous spawning;
results enter the invoking agent's history and resume it when idle. Explicit
cancellation suppresses automatic restart. Session shutdown owns cleanup.

The coding harness supports YAML `execution` settings and waits for background
work before reporting its final result. See [background work and examples](/docs/sdk/background/)
for lifetime options, direct-invocation scope, limits, and the Go/YAML APIs.

### Editing existing files

`edit` accepts either `path` plus `old_string`/`new_string`, optionally
`replace_all`, or `path` plus an apply_patch-style `patch`. Each call changes one
existing workspace file. Descriptions recommend a format for the current model;
both remain available. Matching follows OpenCode-inspired tiers and rejects
ambiguous targets. See [edit formats, callback descriptions, and OpenCode credit](https://github.com/tfukaza/zenloop/blob/main/docs/edit-tool.md).

### Custom tools and coordination

Define a Go struct with metadata constants with `Run(tool.Context, Input) (Output, error)` and register its value directly. The generator supplies `tool.Tool` methods and derives object schemas from the argument/result types. Optional field constraints, explicit schema files, and runtime hooks cover contracts that require them. See [tool authoring and generation](/docs/sdk/tool-generation/). Results remain validated JSON objects, and errors remain separate from valid partial data.
`tool.Definition.DescriptionCallback` optionally renders guidance from an owned
agent snapshot before each model request. The same resolved descriptions appear
in the tool/skill system prompt and provider-native roster. `model.ToolDefinition`
contains only resolved wire data. Every `model.Model` implements `ModelID() string`
as well as `Generate`; wrappers forward the underlying ID without I/O.
`model.ToolCall` and `model.ToolResult` carry protocol data; executable
tools remain in `tool`. The typed
context embeds `context.Context`, carries the model's `CallID` and an independently
owned `Agent *agentctx.Agent` snapshot, and exposes the session-owned filesystem
as `ctx.Files`. Tools must not close that shared filesystem. Use
`ctx.Files.ReadText(ctx, path, maxBytes)` or
`ctx.Files.WriteText(ctx, path, content)` in
custom text-file tools. `tool.DecodeArguments` provides strict
decoding into a struct. The registry compiles frozen parameter schemas once and
validates model arguments before invoking tools. Invalid arguments become tool
error results the model can correct; handlers are not invoked. Schemas default
to JSON Schema Draft 2020-12 with standard format assertions. References must
resolve within the supplied schema; external resources are not loaded. Invalid
schemas fail agent construction. Individual tools still validate business rules
and Go representation constraints such as integer overflow.

All tools may run concurrently, including writes and shell commands. Session
`WriteText` and `UpdateText` operations serialize on the shared filesystem handle. External writers, shell commands, and custom resource access require
application-owned coordination. Developers
own shared-resource coordination and can wrap tools or supply custom tools.
`examples/locking.WithGate` demonstrates optional, cancellable serialization
using a shared application-owned gate.

Each session creates exactly one root agent, which owns its conversation and
stable identity. `session.Agents()` returns roster snapshots; `agent.Snapshot()`
reports idle/running/failed state. `agent.Tasks()` retains task handles and results.
Each agent allows one active task; overlapping starts return `ErrBusy`. Custom models and tools must permit concurrent calls and
honor context cancellation; Zenloop cannot forcibly stop arbitrary Go code.
The concurrency limit is per task, not global across agents or sessions.

### Go subagent declarations

A parent selects Go-defined recipes directly. Each child supplies its own model:

```go
reviewer := &sdk.Agent{
    Name:        "reviewer",
    Description: "Reviews code for correctness and security.",
    Parameters: agentctx.AgentParameters{
        Model:        selectedModel,
        SystemPrompt: "Review the supplied code carefully.",
    },
}
reviewer.Subagents = []*sdk.Agent{reviewer} // Recursive recipes are allowed.
root.Subagents = []*sdk.Agent{reviewer}
```

Assemble definitions before `sdk.NewSession`. Construction snapshots the entire
reachable graph and validates each unique definition once, including its model,
limits, tool schemas, and skill metadata. Child names/descriptions must be nonblank;
nil children and duplicate sibling names are errors. A root used as its own child
must meet the child metadata rules too. Shared references and cycles are preserved.

Preparation evaluates tool-definition metadata but performs no model requests,
tool execution, behavior callbacks, or skill-body reads. It creates only the root
runtime agent. Model/tool implementations and captured application state remain
shared under their existing contracts.

The coding harness also provides an opt-in [`refresh_catalogs` tool](/docs/harness/reload/)
for selecting newly written file-based subagents and skills during a session.

`agent.Subagents()` returns direct-child `[]agentctx.SubagentInfo` names and
descriptions in declaration order. The same independently owned metadata is
available through `agent.Snapshot().Subagents` and tool/callback
`ctx.Agent.Subagents`. These are definition descriptions, not running-agent IDs;
`session.Agents()` remains the runtime roster. Available definitions advertise
the asynchronous `spawn_agent` tool within the existing tools section. See
[background work](/docs/sdk/background/) for spawning and retained child tasks.

### Skills

The harness discovers `.agent/skills/*/SKILL.md` beneath the session directory.
Its baseline `skills` list selects names; discovered skills are not all enabled.
Selected metadata is supplied before SDK construction, and the SDK automatically
registers `load_skill` for a nonempty selected list. File-defined subagents inherit
the baseline list unless their own `skills` list replaces it; `skills: []` clears it.

Only names/descriptions enter the composed system prompt. The `load_skill` tool
reads the full skill file when requested and returns its absolute or session-relative
resource directory. Scripts/references are accessed through the existing shell/read
tools. Explicit roots and skill paths may be absolute, parent-relative, or symlinks. Loading a skill
does not add further tools, run scripts, or grant permissions;
`allowed-tools` metadata is informational in this prototype.

Skills are always files. SDK metadata identifies a relative or absolute `SKILL.md`;
it contains no instruction text or loading callback. SDK construction does not
parse YAML or discover directories. Supply selected file references explicitly:

```go
agent := &sdk.Agent{
    Name: "assistant",
    Parameters: agentctx.AgentParameters{
        Model: selectedModel,
        SystemPrompt: "Help with the task.",
    },
    Tools: tools,
    Skills: []skill.Definition{
        {
            Name: "write-greeting",
            Description: "Writes a greeting using the supplied script.",
            Path: "examples/skills/write-greeting/SKILL.md",
        },
    },
}
```

For metadata parsed from files, `/code` provides
`DiscoverSkills(ctx, files, roots)`, where `files` is a session-owned `workspace.FS`.
Only names/descriptions are read during discovery; instruction files are read on
demand through the runtime session's filesystem. The coding harness performs that
handoff automatically; see its configuration example below.

### Limits and failure behavior

| Setting | Default |
|---|---|
| Model calls per task | 32 |
| Concurrent tools per task | 4 |
| Timeout per model request | 120 seconds |
| Timeout per tool call | 60 seconds |
| Numbered read text / raw skill load | 1 MiB each |
| Read page | 2,000 lines |
| Search results / glob paths | 200 / 1,000 |
| Search JSON output | 64 KiB |
| Captured shell stdout / stderr | 64 KiB each |
| Maximum model output tokens | 4,096 |
| Automatic provider retries | Disabled |

Zero-valued library limits select defaults; negative values are invalid.
Read-file and shell-output limits can be configured on their concrete tool structs.
The automatically registered skill loader uses the 1 MiB default and rejects
oversized skills. Numbered reads paginate within their text budget; an oversized
first selected line is an error. Search reports truncation and skipped files. Shell output is drained but only its
bounded prefix is retained, with explicit truncation flags. This does not compact
or truncate conversation history.

Unknown tools, invalid arguments, panics in tools, and individual tool failures or
timeouts become error results the model can recover from. A batch is fully joined
before the next model request, and results retain their original call order.
Provider/protocol failures, incomplete output, task cancellation, and model-call
exhaustion end the task. No tools are executed when the model response is
incomplete or no model-call budget remains to consume their results.

After a terminal failure the agent remains retained but cannot resume
(`ErrAgentFailed`); inspect `session.History()` and create a new session.
Completed side effects are not rolled back. Native replay data is opaque and
immutable; history snapshots are not a persistence format. Model/provider changes
use a request-only history projection; stored native replay remains untouched.
Provider-specific signed-prefix restrictions still apply.

`task.Cancel()` requests cancellation of one task. `task.Wait(ctx)` or `task.Done()`
establishes that its model/tool work and callbacks have stopped. `session.Cancel()`
closes admission and requests cancellation of all owned work; `session.Close(ctx)`
also waits for subtree cleanup. Root shutdown closes shared filesystem handles;
child shutdown leaves shared resources alive. Canceling the backend context
starts root cleanup automatically. Closing a session preserves retained agent and task inspection records. Root deletion explicitly removes its agent state while issued task results remain available.
Cancellation is cooperative: custom Go code must honor its context.

`Agent` is a reusable recipe with top-level name and description,
`Parameters agentctx.AgentParameters`, selected tools/skills, and typed callbacks.
Parameters hold the model, static system prompt, limits, and timeouts. Session
construction snapshots metadata, parameters, and selection slices across the
reachable definition graph; changing a source definition does not reconfigure
the session. Model/tool implementations
and captured callback state remain shared under their concurrency contracts.
`agent.Name()`, `agent.Description()`, and `agent.Parameters()` expose inspection
values. `Session.Update` queues individual field patches for the next completion boundary and returns an
operation handle; `AgentCallbacks.Configure` optionally resolves per-turn overrides. See
[runtime configuration and examples](/docs/sdk/configuration/).

`SessionConfig.WorkingDir` selects the shared working directory; an empty value
resolves to the process directory once at construction. It must exist.
`session.WorkingDir()` returns the resolved absolute path. Tools receive the same
filesystem through `tool.Context.Files`; no process-wide `os.Chdir` is used.

Each callback receives one context argument embedding `context.Context` and
containing `Agent *agentctx.Agent`, which references `Session *agentctx.Session`.
Read `ctx.Agent.Name`, `ctx.Agent.Description`, `ctx.Agent.Parameters`,
`ctx.Agent.Session.WorkingDir`, `ctx.Agent.ID`, and `ctx.Agent.Session.ID`.
These are independently owned metadata/parameter snapshots, not management handles;
the model implementation remains shared. Other fields supply history, an editor,
a prepared request, task ID, or event payload. Application state belongs in a typed,
concurrency-safe object captured by a receiver or closure; a scratch-state API is
not implemented.

Every model request has four XML-delimited sections in order: `<system-prompt>`,
`<system-metadata>`, `<tools>`, and `<skills>`, including empty sections. Tools
include full argument schemas and also go through the native provider tool API;
skills include only names/descriptions. Automatically generated text is XML-escaped.
Callback output is verbatim section content and may include developer-owned
nested markup; callbacks are responsible for their own XML content.

`SystemPromptCallback` has signature `func(PromptContext) (string, error)` and runs
before each model call when set. Otherwise `Parameters.SystemPrompt` supplies
static guidance. YAML's `system_prompt` populates that static field. An explicit
callback overrides it, including when returning empty text; errors propagate
without fallback.
`SystemMetadataCallback` uses the same signature. Nil selects
`DefaultSystemMetadata`, which describes the name (when set) and working
directory. A custom callback replaces it; returning empty text suppresses metadata.
To extend the default:

```go
agent.Callbacks.SystemMetadata = func(ctx sdk.PromptContext) (string, error) {
    metadata, err := sdk.DefaultSystemMetadata(ctx)
    if err != nil { return "", err }
    return metadata + "\nExecution mode: review", nil
}
```

Prompt and metadata errors or cancellation prevent the provider call. The complete
composed prompt is sent separately from conversation history through OpenAI's
`instructions`, Claude's `system`, Gemini's `system_instruction`, or Mercury's
system-role message. It is never appended as regular user input or retained in
history. `BeforeModel` and token counting inspect that complete frozen request.

`AgentCallbacks.OnEvent` is a slice of `EventCallback` functions receiving
`EventContext`. Each function
observes model/tool/task activity through `ctx.Event` and carries session, agent,
and task identity in its context. Final events still arrive after cancellation. Events are synchronous and
serialized per agent; shared callbacks
must synchronize themselves and must not panic. Callbacks run without state locks
and may inspect snapshots or request cancellation, but must not wait for their
own task or call a blocking session close. The agent stays busy through `TaskEnd`.
Model-completion events expose readable reasoning summaries and provider
diagnostics; opaque signatures remain private replay data.

This refactor replaces `New(Config)`, `agent.NewSession()`, and synchronous
`session.Run()` with `NewSession`, `session.Start()`, and `session.Wait()`.
`model.Request.SystemPrompt` replaces `Instructions`; the CLI uses
`--system-prompt` instead of `--instructions`.

[Context compaction](/docs/sdk/context/) defaults on in the coding harness at 80% of
the model's usable input window. Override or disable it in `.agent/config.yaml`.
The SDK keeps it opt-in through `AgentCallbacks.ManageContext`; the imported helper
owns summarization, budgets, and logging. Custom models/endpoints require explicit
input-window metadata or a fixed compaction threshold.

### Development

The main SDK package lives under `sdk/`, alongside `sdk/agentctx`,
`sdk/workspace`, `sdk/model`, `sdk/provider`, `sdk/tool`, and `sdk/skill`.
Coding configuration, YAML parsing, and file discovery live in `code/`; the SDK
does not import that harness or its YAML parser. Private helpers live beneath their owning package; shared messaging wire code
remains in root `internal/`. `code/cli/` consumes the coding harness and SDK. Import paths
have moved without compatibility forwarding packages.

```sh
go test -race ./...
go vet ./...
sh scripts/check-builds.sh
```

Tests use fake models and local HTTP servers running through the real adapters.
They exercise conversation retention, tool scheduling/recovery, native metadata
replay, skills/scripts, cancellation, and vendor isolation. The build script
checks the core, every CLI tag combination, and all single-provider examples.

Optional live smoke tests incur vendor API charges. Set `ZENLOOP_LIVE_TESTS=1`,
set the matching provider environment variable, and set one or more of `ZENLOOP_OPENAI_MODEL`,
`ZENLOOP_ANTHROPIC_MODEL`, and `ZENLOOP_GEMINI_MODEL`, then run:

```sh
go test ./internal/integration -run TestLiveProviders -v
```

## Benchmark

The [permanent resource suite](https://github.com/tfukaza/zenloop/blob/main/garden/evaluation/RESOURCES.md) measures Zenloop
memory, CPU, HTTP traffic, and I/O using deterministic models. It includes history
growth, idle sessions, all four native adapters, and Garden/Valkey controls:

```sh
python garden/evaluation/resources.py --suite quick --output bin/resources-quick
```

Full runs and separate diagnostics are documented in the suite reference.

`bench/` is a git submodule pointing at
[agent-harness-resource-bench](https://github.com/tfukaza/agent-harness-resource-bench): a fake-LLM arena
that measures harness overhead for Google ADK, LangGraph, Pydantic AI, Vercel AI SDK, OpenAI Codex SDK,
Pi, and the Claude Agent SDK. Zenloop participates as a native Go executable using its OpenAI adapter.

```sh
git submodule update --init
cat bench/README.md   # dependency setup
sh scripts/bench.sh run --scenario startup,context-ramp,tool-loop --repeats 3
sh scripts/bench.sh validate
```

Reports worth keeping live in `bench/reports/`.
See the [memory profiling study](https://github.com/tfukaza/zenloop/blob/main/docs/archive/memory-profile.md) for the 26.7 MiB RSS
breakdown, allocation profiles, and measured optimization candidates.

The separate [messaging evaluation](https://github.com/tfukaza/zenloop/blob/main/experiments/messaging/README.md) compares an
embedded queue with Valkey Streams, including client and server resource cost.
It includes a runnable demo and [resource report](https://github.com/tfukaza/zenloop/blob/main/docs/archive/messaging-backend-evaluation.md).
The SDK now provides an explicitly constructed [embedded broker](/docs/sdk/messaging/)
through backend-neutral `messaging.Broker` and `messaging.Agent` interfaces:

```sh
go run ./examples/messaging
```

The [example](https://github.com/tfukaza/zenloop/blob/main/examples/messaging/main.go) covers direct publication, non-draining
inspection, failed/successful saves, named broadcasts, membership, and owner deletion.
No session behavior is enabled automatically. The optional [Zenloop Garden prototype](/docs/garden/architecture/)
supplies direct inboxes and broadcast channels over a private Unix socket, with
durable shared payloads, restart recovery and heartbeat expiry. Wire and store
contracts remain version 1; it remains a local-only prototype. See the [Zenloop Garden resource report](https://github.com/tfukaza/zenloop/blob/main/docs/archive/zengarden-channels-evaluation.md).

The subsequent [integrated SDK resource evaluation](https://github.com/tfukaza/zenloop/blob/main/docs/archive/zengarden-integrated-evaluation.md)
evaluates 792 valid macOS/Linux trials with providers, histories, tools and real
delivery. Delivery formatting allocates substantially less. The permanent suite
now flags clients above a 32 MB RSS target; Zenloop has no process RAM cap.
The [channel contracts](/docs/sdk/messaging/)
describe the standalone broker's current behavior.

### Edit the working context

Agents keep their current messages in a private doubly linked list. IDs remain
stable across moves; removed messages are released rather than retained in RAM.
`History()` now returns the current committed conversation even during a task.
Use `ContextWindow()` for an immutable ordered view with IDs. Iterate with `All()`
or inspect with `Len()` and `At()`. Use an explicit `Input()` construction value
when editing; see the [immutable model API](/docs/sdk/history/).

```go
err = session.EditContext(ctx, func(ctx sdk.ContextEditContext) error {
    e := ctx.Editor
    ids, err := e.IDs()
    if err != nil { return err }
    if len(ids) > 10 { return e.Select(ids[len(ids)-10:]...) }
    return nil
})
```

Raw selection must preserve complete tool exchanges. Prefer `UnitCursor`,
`SelectUnits`, `RemoveUnits`, and `MoveUnitBefore` when tool calls are present.
Individual edits apply immediately; earlier edits survive later errors. An invalid
idle edit can be repaired with another edit; starting work rejects invalid context.
Editors expire when their callback returns. Starting work during idle editing
returns `ErrBusy`, and session shutdown cancels and joins the editing callback.

`AgentCallbacks.PrepareContext` receives a scoped editor before every model call.
Its `ContextPreparation.SystemNotices` adds request-only user messages marked
`[System notice]`. The prompt and metadata callbacks see immutable views of the edited
working conversation. `BeforeModel` then receives the frozen `PreparedRequest`; call
`Request.TokenCount(ctx)` there for on-demand input counting, or
`CachedTokenCount()` for a read without network access. Counts distinguish unknown
from zero and describe the complete request, not the next window after a response.
OpenAI and Claude support preflight counting; Gemini Interactions and Mercury report usage
but return unsupported for preflight. Counting does not run automatically.

Set `SessionConfig.TranscriptDir` (CLI: `--transcript-dir`) to retain append-only
JSONL records under a session directory. Original messages are recorded once;
structural edits record affected message IDs rather than another full window.
Records use a bounded 16 KiB buffer per enabled transcript. Flushes occur at task
completion before terminal callbacks and `Wait`, explicit context-edit completion,
delivery-save completion before acknowledgment, and shutdown; a full buffer flushes
earlier. Write errors can surface after in-memory edits have been accepted and do
not roll them back. A failed flush fails the agent and rejects later work.
`Session.Close` joins owned work, flushes, and closes the transcript file. Without logging,
pruning discards removed content. Logs exclude opaque native replay and temporary
notices and cannot restore a session. Provider signatures remain intact;
a provider can reject edits that invalidate a signed prefix, with no automatic
stripping or retry.

### Coding-harness configuration

The harness automatically discovers this layout beneath `--cwd` or
`codeyaml.SessionConfig.WorkingDir`, with no ancestor or home-directory search:

```text
.agent/
    config.yaml
    subagent/
        reviewer.md
    skills/
        coding-guidelines/
            SKILL.md
```

`.agent/config.yaml` separates construction-time `session` settings, inherited
agent `defaults`, and `root` overrides. Each file-defined child overlays its
own settings on `defaults`, not on its parent or the root CLI overrides.
Names and descriptions identify each agent independently.

```yaml
session: {}
defaults:
  model:
    client: anthropic
    id: your-model-id
  tools: [read, write, edit, bash, search, glob]
  skills: [coding-guidelines]
root:
  name: coder
  system_prompt: Implement the requested change and validate it.
  subagents: [reviewer]
```

`.agent/subagent/reviewer.md` uses YAML frontmatter and a Markdown prompt body:

```markdown
---
name: reviewer
description: Reviews code for correctness and security.
tools: [read]
subagents: []
---

Review the supplied code carefully.
```

Omitted settings inherit the baseline. Model/limit fields merge individually;
supplied lists replace earlier lists, and `[]` clears them. A nonblank child body
replaces the baseline prompt; blank bodies inherit it. The baseline `subagents`
list also inherits, so terminal agents can use `subagents: []`. Subagent names resolve
only file definitions; cycles and shared references are supported. Go subagents
remain direct SDK references.

```sh
bin/zlc --cwd /path/to/project --prompt 'Summarize this project.'
```

Missing configuration uses the helpful-agent prompt, existing execution limits,
and standard coding tools, with no invented model ID. Missing discovery directories
are allowed. Malformed present files, duplicate names, invalid settings, and
unknown selected names are errors. Only selected definitions bind models/tools;
skill bodies remain on-demand reads.

`--config` and `--skills-dir` have been removed. Working directory and transcript
location are host Go/CLI settings, not YAML fields. Existing provider/model,
prompt, tool, and execution-limit flags override only the root. A root `--model`
flag does not become a child default; place shared model settings in the file.

Construct with `codeyaml.NewSession(ctx, options)`, where `codeyaml.SessionConfig` holds
`WorkingDir`, `TranscriptDir`, `RootOverrides`, optional root `Model`, optional
`ResolveModel`, and compiled `Subagents`. YAML model selection binds to the
harness's compiled adapters without requiring a factory. See the [complete
Go example](https://github.com/tfukaza/zenloop/blob/main/docs/archive/agent-definition-plan/03-harness-discovery.md#go-construction-and-customization).

For custom Go behavior, load the SDK input first and then modify it:

```go
config, err := codeyaml.LoadSession(ctx, options)
if err != nil { return err }
config.Root.Callbacks.SystemPrompt = customPrompt
config.Root.Subagents = append(config.Root.Subagents, goReviewer)
session, err := sdk.NewSession(ctx, config.Root, config.Config)
if err != nil { return err }
defer session.Close(context.Background())
```

A non-nil Go callback overrides static YAML guidance, including empty callback
output. `LoadSession` closes its temporary discovery filesystem; the SDK owns its
runtime filesystem. Editing configuration later does not mutate loaded definitions.
Unsupported fields are rejected. Root/agent files are bounded to 1 MiB and agent
frontmatter to 64 KiB, with bounded UTF-8 reads. These files use a familiar format,
not drop-in compatibility with another harness's tools or behavior.

MCP, inter-agent steering, TOML, templates, automatic file watching, and durable
restoration remain future work. The SDK remains Go-first, explicit, and independent of YAML discovery.

The file-independent Go configuration API is documented in [configuration](/docs/harness/embedding/).
`codeyaml` denotes `github.com/tfukaza/zenloop/code/yaml`; only this optional adapter loads files.



## Continue reading

- [Embed the coding harness in Go](/docs/harness/embedding/)
- [Configuration and the .agent layout](/docs/harness/configuration/)
- [Built-in coding tools](/docs/harness/tools/)
- [Command execution and sandboxing](/docs/harness/sandbox/)
- [Reloading and live configuration](/docs/harness/reload/)
- [CLI command reference](/docs/harness/cli/)
- [Credentials and deployment](/docs/harness/deployment/)
- [Harness API index and troubleshooting](/docs/harness/api/)

