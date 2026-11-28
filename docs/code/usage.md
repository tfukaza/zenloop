# CLI command reference

The CLI is the file-configured application entry point. Provider build tags restrict included adapters; ordinary library consumers choose adapters by imports. Use explicit provider model IDs. Authentication, cwd selection, headless prompting, tool selection, and sandbox activation are separate controls. The usage contract below documents the executable's supported commands and workflow.

The lightweight agent harness for efficiency and precise control.

Focuses on the essentials like tool call and subagents while cutting fat (voice, streaming, etc.)

Agent retention, wake-up, and deletion: [Agent lifetime](../sdk/agent-lifecycle.md).

The optional [browser workspace](../../code/ui/README.md) hosts sessions through a Code server.

Session and agent architecture: [Sessions, agents, tasks, and dynamic system prompts](../sdk/session-agent-design.md).

## Prototype

Zenloop provides a Go library and a headless CLI with OpenAI, Claude, Gemini, and Mercury
adapters, custom tools, concurrent tool calls, and on-demand Agent Skills loading.
The editable working conversation stays in memory; optional transcript logs retain
original messages on disk. [Context compaction](../sdk/compaction.md) is off by default
in the SDK and on by default in the coding harness, triggering above 80% of the
model's usable input window through a replaceable helper. Code can restore a
saved session for another assignment. Interrupted work must be resubmitted.
Subagents have independent histories and retained tasks, and tools
can run in the background with automatic completion delivery. The coding harness automatically loads
its `.zenloop/` configuration and named file definitions.

Agents can opt into [structured results](../sdk/structured-results.md) with an
output schema. They submit validated JSON through `submit_result`; ordinary
agents continue to return text.

Requires Go 1.26+; the shell tool supports Linux and macOS.

### Build the CLI

```sh
mkdir -p bin
go build -o bin/zlc ./code/cmd/zlc
# Optional restricted vendor builds:
go build -tags zenloop_openai -o bin/zlc ./code/cmd/zlc
# Other choices: zenloop_anthropic, zenloop_google, zenloop_inception, zenloop_all
go build -tags 'zenloop_openai,zenloop_anthropic' -o bin/zlc ./code/cmd/zlc
bin/zlc providers
```

For macOS keychain access across local rebuilds, use the
[signed build and authorization setup](credentials.md#macos-application-identity-and-updates).

An untagged build includes all four providers. Vendor tags are additive and
restrict the executable to the selected providers. Only providers selected by the resolved definition graph
are constructed when running. Library consumers select vendors by importing
their adapter packages; build tags are unnecessary for library use. The core
and adapters use Go’s standard HTTP and JSON libraries, with no vendor SDK dependencies.
Only imported adapters are compiled into a library application.

The SDK's shared isolation helpers and the standard CLI have no concrete runtime
adapter by default. The optional Docker adapter is imported from
`sdk/tool/sandbox/docker` in Go applications. To compile it into the CLI, use
`go build -tags zenloop_sandbox_docker -o bin/zlc ./code/cmd/zlc`; combine that
tag with any provider tags as needed. `zenloop_all` enables providers only.
Compilation does not activate isolation: sessions must explicitly select
`--sandbox docker`. No runtime is detected or installed automatically. See
[execution adapters and their guarantees](sandbox-execution.md).

The remaining runtime dependencies are the YAML organization's maintained parser,
JSON Schema validation, and the Go project's `x/text` package. See the
[CPU, memory, and dependency review](../archive/efficiency-dependency-review.md) for
their rationale, measured optimizations, and resource limits.

### Save and continue a session

`zlc serve` saves its sessions automatically. Add `--save` to save a standalone
assignment, then pass its session ID to `zlc resume` with a new prompt:

```sh
bin/zlc --cwd /path/to/project --save -p 'Review the test suite'
bin/zlc sessions --cwd /path/to/project
bin/zlc resume --cwd /path/to/project --session SESSION_ID -p 'Summarize your findings'
```

Use `--json` on a saved run to include `session_id` in the result. Text mode
writes the ID to stderr and the answer to stdout. Resume uses the saved
configuration. Sandbox bindings selected with `--sandbox` currently require
an unsaved standalone run. Sessions that require the server’s project messaging
tools can be resumed through `zlc serve`.

Code keeps one private JSONL journal per session under the user state directory,
grouped by canonical project path. Set `ZENLOOP_STATE_DIR` to an absolute path
to choose a different state directory. One process owns each project store. If
`zlc serve` owns the store, inspect and restore sessions through its authenticated
`/api/v2` API.

The worker lists loaded and saved sessions and can inspect histories and receipts
from either. `POST /api/v2/sessions/{id}/restore` with an empty JSON object
loads a saved session. After a crash, accepted inputs still waiting to run and
unfinished tasks are marked `interrupted`. After restoring, submit a new
assignment to start work. Closing a session keeps its history and releases its
inboxes.

### Hibernate idle conversations

Set `session.idle_hibernate_after` in `.zenloop/config.yaml` to a duration such
as `5m` for durable sessions. The default is disabled. An idle agent releases
its in-memory conversation and request cache while retaining its inbox and
identity. Inspect its saved history through the worker without waking it.
An eligible message or new assignment reloads the committed context. If
the read fails, inspect `residency_error` and the pending input through the API.

### Inspect definitions and fork conversations

Use `zlc definitions --cwd /path/to/project --json` to list named agent, team,
and workflow declarations and check their references. The worker exposes the
same catalog at `GET /api/v2/definitions`. Run a standalone agent with
`zlc run --cwd /path/to/project --agent reviewer -p 'Review the tests'`, or
select its YAML or Markdown definition with `--file`. Use `--inputs` with a
JSON object for named input values and `--save` to keep the conversation.
Use `--team review` for a declared team. Code starts the required roles and
returns the lead's result after the members settle.

Use `POST /api/v2/sessions/{id}/agents/{agent}/fork` with an empty JSON object
to prepare an idle child with the selected agent's complete conversation.
Start the child explicitly with a new assignment. Its history and inbox belong
to the new identity. To let a model start its own fork, add `fork_agent` to its
configured tools. Its assignment starts asynchronously from the boundary
before the current tool-call batch.

### Run a workflow

Put workflow YAML under `.zenloop/workflows`. Run a named workflow with
`zlc run --workflow review -p "Fix the bug" --save --json`, or use `--file`
with a path relative to the project. See the [three-reviewer example](#three-reviewer-workflow).

A workflow input declared as `null` is required. Other JSON-compatible values
are defaults. `-p` supplies the named `assignment` input. Bind values from
`inputs`, completed `steps`, or the `previous` iteration of the innermost
repeat. The first iteration omits `previous` input bindings. Agent and team
steps expose `text` and structured `output` when configured. Blocks expose
their child results under `steps`. Nested workflows expose their named
results under `output`. Parallel branches receive the same visible results
and publish their outcomes at the join.

Use `--worker URL --idempotency-key KEY` to start a hosted run with the
`ZLC_WORKER_TOKEN` environment variable. Add `--detach` to return after
admission. Use `zlc runs list --worker URL` or
`zlc runs inspect|wait|cancel --worker URL RUN_ID`. With the worker stopped,
saved runs can be listed and inspected with `--cwd`.

Hosted runs persist automatically. Retrying an identical submission with
its original key returns the same run. A different request needs a different
key. Disconnecting a waiter leaves execution active. Worker restart marks
unfinished runs interrupted, retains committed outcomes and sessions, and
leaves rerunning to an explicit new submission. Run output and named inputs
are stored in the private project journal. Keep secrets in provider and tool
configuration.

Machine mode emits one JSON run result on stdout. Exit codes are 0 for
success, 2 for an exhausted repeat, 1 for failure, and 130 for cancellation
or interruption. The corresponding worker endpoints are `POST /api/v2/runs`
with an `Idempotency-Key` header, `GET /api/v2/runs`,
`GET /api/v2/runs/{run}`, and `POST /api/v2/runs/{run}/cancel`. Use
`StartRun`, `Runs`, `Run`, `WaitRun`, and `CancelRun` from the Go client.

#### Start a run from an agent

Enable model-triggered runs explicitly with `--enable-model-runs` on
`zlc serve`, `zlc -p`, `zlc resume`, or a standalone `zlc run --agent`.
Add grants to `.zenloop/config.yaml` using definition names.

```yaml
session:
  model_runs:
    root: [workflow:review]
    agents:
      maintainer: [team:reviewers, workflow:review]
```

The grant identifies the ordinary root or a named agent definition. Standard
tool policy can deny `run_definition` and `run_status`. The process approves
the caller definitions, grants, and target recipes at startup. A changed
caller definition loses dispatch on reload until an operator restarts with
approval. A running process continues to use its approved target recipes.
Model-triggered runs use the project's normal workspace. Team and workflow
participants run their declared composition.

Call `run_definition` with one of `team` or `workflow`, and supply
`assignment` or named `inputs` as required by the target. By default the
tool waits. Set `background: true` to return a `run_id` after admission.
Use `run_status` with that ID to inspect the result, or with `wait: true`
to wait. With no ID, the tool lists the calling agent's runs. Tool deadlines
end a wait while the run continues. Each caller session can have one active
model-triggered run. Closing the session cancels it, including when a
standalone CLI invocation exits. Hosted runs and runs from saved standalone
sessions appear in `zlc runs` with the caller's identity.

#### Inspect and reload settings

```sh
zlc settings inspect --cwd /path/to/project
zlc settings inspect --worker "$WORKER_URL"
zlc settings inspect --worker "$WORKER_URL" --session "$SESSION_ID" --agent "$AGENT_ID"
zlc settings reload --worker "$WORKER_URL" --session "$SESSION_ID" --agent "$AGENT_ID"
```

Settings commands print JSON. Worker commands use `ZLC_WORKER_TOKEN`.
Project inspection lists declared models and credential availability. Keychain
and environment status describe presence only. Per-agent inspection reads the
last committed model, image setting, and limits, including for saved or
hibernated agents. Edit YAML and reload the loaded agent to apply changes at
the next runtime boundary. A rejected reload keeps the previous configuration.
Client connections and session-wide limits are chosen when a session is created.
Pinned or active run settings cannot be reloaded.

The Go client provides `ProjectSettings`, `AgentSettings`, and
`ReloadSettings`. The authenticated worker exposes `GET /api/v2/settings`,
`GET /api/v2/sessions/{session}/agents/{agent}/settings`, and
`POST /api/v2/sessions/{session}/agents/{agent}/reload` with an empty JSON object.

#### Three-reviewer workflow

This example assumes the project declares an `implementer` and a `reviewer`.
Give the reviewer an `output_schema` requiring a boolean `approved` and a
string `findings`. Each role reviews the same patch from a different angle
and the implementer receives all three previous verdicts before revising.

```yaml
version: 1
kind: Workflow
name: review
inputs: {assignment: null}
steps:
  - name: rounds
    repeat:
      limit: 3
      steps:
        - name: implement
          invoke:
            definition: agent:implementer
            reuse: implementer
            instruction: Implement or revise the change, then summarize it.
            inputs:
              assignment: inputs.assignment
              correctness: previous.review.steps.correctness.output
              coverage: previous.review.steps.coverage.output
              maintainability: previous.review.steps.maintainability.output
        - name: review
          parallel:
            - name: correctness
              invoke:
                definition: agent:reviewer
                instruction: Review the change for correctness.
                inputs: {patch: steps.implement.text}
            - name: coverage
              invoke:
                definition: agent:reviewer
                instruction: Review the change for gaps in test coverage.
                inputs: {patch: steps.implement.text}
            - name: maintainability
              invoke:
                definition: agent:reviewer
                instruction: Review the change for maintainability.
                inputs: {patch: steps.implement.text}
      until:
        all:
          - {value: steps.review.steps.correctness.output.approved, equals: true}
          - {value: steps.review.steps.coverage.output.approved, equals: true}
          - {value: steps.review.steps.maintainability.output.approved, equals: true}
output: {patch: steps.rounds.steps.implement.text}
```

### Connect a Go client

Start `zlc serve --cwd /path/to/project --listen 127.0.0.1:0` under a
supervisor. Send a JSON line containing a random `token` on stdin and keep
stdin open for the worker's lifetime. Read the protocol version and loopback
URL from the first stdout line. Treat that line and token as a single
handshake and pass them to `code/client.New`.

The Go client exposes session and agent inspection, task startup, message
receipts, cancellation, and state invalidations over SSE. On reconnect,
reread authoritative state in the ready callback. The [worker client
example](../../code/examples/worker-client/main.go) takes the worker URL and token
through `ZENLOOP_WORKER_URL` and `ZENLOOP_WORKER_TOKEN`.

### Share messaging across Code backends

`zlc serve` starts with an in-process broker. To share inbox and channel
messaging across independently hosted backends, run `zlc-broker` and start
each backend with the same endpoint and namespace:

```sh
bin/zlc serve --cwd /path/to/project \
  --broker-socket /absolute/path/to/broker.sock --broker-namespace demo
```

For authenticated HTTPS, supply `--broker-endpoint`, `--broker-namespace`,
`--broker-ca`, `--broker-cert`, and `--broker-key`. A backend announces
readiness after connecting. See the [Code broker guide](broker.md)
for setup, authentication, and lifecycle details.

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
configure an optional keychain source. Named clients in `.zenloop/config.yaml`
select direct credentials or a gateway. Environment credentials never fall back
to a keychain. Go clients also support credential and request-authentication
callbacks. Command helpers, direct key files, and automatic `.env` loading are
unsupported. Model IDs remain explicit. See [credentials and CI/CD](credentials.md).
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
See [coding tool inputs, limits, and migration](coding-tools.md).

The shell starts in the session directory and runs through `bash --noprofile --norc -c`, inheriting the process environment and permissions. No per-call `cwd` argument is accepted. Cancellation kills its process group. `--shell-env` and Go shell environment allowlists have been removed. Command isolation remains optional: the separately imported or compiled Docker adapter isolates individual command tools. Explicitly exposed host tools still run with the Zenloop process's access, even when called from a tool container. Zenloop does not launch or enforce whole-process isolation. See [execution isolation and structured results](sandbox-execution.md).

### Embed the library

```go
client, err := openai.NewClient(openai.ClientConfig{Connection: provider.EnvironmentConnection()})
if err != nil {
    return err
}
m, err := client.SelectModel(openai.ModelConfig{Model: "gpt-6.1-sol", ReasoningEffort: "high"})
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
Runnable single-vendor examples are in `examples/`; set `ZENLOOP_MODEL` and the matching provider environment variable, then pipe a prompt to `go run ./sdk/examples/openai` (or another
vendor's example).

Adapters call OpenAI Responses, Anthropic Messages, Gemini Interactions, and
Mercury Chat Completions directly through Go's `net/http` and `encoding/json`.
They retain native reasoning/continuation data in memory, perform no automatic
retries, and use client-managed history. OpenAI and Gemini use `store=false`.
`ClientConfig` owns the endpoint, HTTP client, and typed
`provider.ConnectionConfig`. `ModelConfig` owns the model ID, output limit,
context metadata, and typed in-memory options. For the common case, select one
model with `client.SelectModel` and pass it to `Agent.Parameters.Model`. Multiple-model
and named-client setups are covered in
[advanced authentication](provider-authentication.md). See [provider configuration and reasoning
replay](../sdk/reasoning-providers.md) for controls, diagnostics, and token accounting.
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
completions may independently wake an idle agent. `Session.Update` and `Session.Reload` return operation handles; waiting for
application is separate from waiting for the consuming task to finish.
See [runtime operations and configuration](../sdk/runtime-configuration.md).

### Session lifetime and progress

A task is one request, and a turn is one model call plus its foreground tool batch.
Use `session.Wait(ctx)` for the answer, `session.WaitIdle(ctx)` for current work to
settle, and `session.WaitClosed(ctx)` for shutdown. `session.Done()` closes after the
same cleanup boundary. An idle retained root keeps the session alive; a root with
`DeleteOnTaskEnd: true` shuts the session down after its task ends. Child deletion
alone does not end the session.

`session.Cancel()` requests shutdown without waiting, including from a callback.
`session.Close(ctx)` requests shutdown and joins cleanup. Backend cancellation
also starts cleanup. Waiter cancellation does not stop work. See [agent lifetime](../sdk/agent-lifecycle.md).

For UI progress, register native tracing processors through `SessionConfig.Tracing`.
See [agent tracing](../sdk/tracing.md) for event kinds, recording destinations, and lifecycle ownership.

### Background work

Wrap tools with `tool.WithExecution` to select foreground-only, background-only,
or model-choice execution. `builtin.BackgroundTools()` bundles optional wait,
list, and cancellation controls. Declared subagents expose asynchronous spawning;
results enter the invoking agent's history and resume it when idle. Explicit
cancellation suppresses automatic restart. Session shutdown owns cleanup.

The coding harness supports YAML `execution` settings and waits for background
work before reporting its final result. See [background work and examples](../sdk/background-work.md)
for lifetime options, direct-invocation scope, limits, and the Go/YAML APIs.

### Editing existing files

`edit` accepts either `path` plus `old_string`/`new_string`, optionally
`replace_all`, or `path` plus an apply_patch-style `patch`. Each call changes one
existing workspace file. Descriptions recommend a format for the current model;
both remain available. Matching follows OpenCode-inspired tiers and rejects
ambiguous targets. See [edit formats, callback descriptions, and OpenCode credit](../sdk/edit-tool.md).

### Custom tools and coordination

Define a Go struct with metadata constants with `Run(tool.Context, Input) (Output, error)` and register its value directly. The generator supplies `tool.Tool` methods and derives object schemas from the argument/result types. Optional field constraints, explicit Go schema overrides, and runtime hooks cover contracts that require them. See [tool code generation](../sdk/tool-generation.md). Results remain validated JSON objects, and errors remain separate from valid partial data.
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
`sdk/examples/locking.WithGate` demonstrates optional, cancellable serialization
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

The coding harness also provides opt-in [per-agent reload tools](../sdk/catalog-refresh.md)
for selecting newly written file-based subagents and skills during a session.

`agent.Subagents()` returns direct-child `[]agentctx.SubagentInfo` names and
descriptions in declaration order. The same independently owned metadata is
available through `agent.Snapshot().Subagents` and tool/callback
`ctx.Agent.Subagents`. These are definition descriptions, not running-agent IDs;
`session.Agents()` remains the runtime roster. Available definitions advertise
the asynchronous `spawn_agent` tool within the existing tools section. See
[background work](../sdk/background-work.md) for spawning and retained child tasks.

### Skills

The harness registers disk skills discovered under `.agents/skills/*/SKILL.md`.
Each agent's resolved `skills` list selects names from the catalog. The default is
empty. File-defined subagents inherit the baseline list unless their own list
replaces it. Use `skills: []` to clear an inherited list.

The SDK advertises assigned compiled skills by name and description. Disk skills
are discoverable under `skills://`. The `load_skill` tool
reads the full skill file when requested and returns its absolute or session-relative
resource directory. Scripts/references are accessed through the existing shell/read
tools. Explicit roots and skill paths may be absolute, parent-relative, or symlinks. Loading a skill
does not add further tools, run scripts, or grant permissions;
`allowed-tools` metadata is informational in this prototype.

SDK recipes supply disk or compiled skill definitions through `Agent.Skills`.
Supply disk skill references explicitly:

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
            Path: "sdk/examples/skills/write-greeting/SKILL.md",
        },
    },
}
```

Use `skill.Discover(ctx, files, roots...)` to discover skill metadata in explicit
directories. Pass a session-owned `workspace.FS` for `files`.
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
[runtime configuration and examples](../sdk/runtime-configuration.md).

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

`SessionConfig.Tracing` selects application-owned processors that observe native
traces, spans, and events. Snapshots contain metadata rather than runtime handles.
Payload capture is explicitly enabled and filtered. Final records still arrive
after cancellation; processors must be thread-safe and return promptly. See
[agent tracing](../sdk/tracing.md).


This refactor replaces `New(Config)`, `agent.NewSession()`, and synchronous
`session.Run()` with `NewSession`, `session.Start()`, and `session.Wait()`.
`model.Request.SystemPrompt` replaces `Instructions`; the CLI uses
`--system-prompt` instead of `--instructions`.

[Context compaction](../sdk/compaction.md) defaults on in the coding harness at 80% of
the model's usable input window. Override or disable it in `.zenloop/config.yaml`.
The SDK keeps it opt-in through `AgentCallbacks.ManageContext`; the imported helper
owns summarization, budgets, and logging. Custom models/endpoints require explicit
input-window metadata or a fixed compaction threshold.

### Development

The main SDK package lives under `sdk/`, alongside `sdk/agentctx`,
`sdk/workspace`, `sdk/model`, `sdk/provider`, `sdk/tool`, and `sdk/skill`.
Coding configuration, YAML parsing, and file discovery live in `code/`; the SDK
does not import that harness or its YAML parser. Private helpers live beneath their owning package; shared messaging wire code
remains in root `internal/`. `code/cmd/zlc/` consumes the coding harness and SDK. Import paths
have moved without compatibility forwarding packages.

```sh
go test -race ./sdk/... ./...
go vet ./sdk/... ./...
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
go test ./code/internal/integration -run TestLiveProviders -v
```

## Benchmark

The [permanent resource suite](../../experiments/broker/RESOURCES.md) measures Zenloop
memory, CPU, HTTP traffic, and I/O using deterministic models. It includes history
growth, idle sessions, native adapters, and Valkey controls.

```sh
python experiments/broker/resources.py --suite quick --output bin/resources-quick
```

Full runs and separate diagnostics are documented in the suite reference.

`experiments/bench/` is a git submodule pointing at
[agent-harness-resource-bench](https://github.com/tfukaza/agent-harness-resource-bench): a fake-LLM arena
that measures harness overhead for Google ADK, LangGraph, Pydantic AI, Vercel AI SDK, OpenAI Codex SDK,
Pi, and the Claude Agent SDK. Zenloop participates as a native Go executable using its OpenAI adapter.

```sh
git submodule update --init
cat experiments/bench/README.md   # dependency setup
sh experiments/scripts/bench.sh run --scenario startup,context-ramp,tool-loop --repeats 3
sh experiments/scripts/bench.sh validate
```

See the [experiments index](../../experiments/README.md) for runners and probes.
Reports worth keeping live in `experiments/bench/reports/`.
See the [memory profiling study](../archive/memory-profile.md) for the 26.7 MiB RSS
breakdown, allocation profiles, and measured optimization candidates.

The separate [messaging evaluation](../../experiments/messaging/README.md) compares an
embedded queue with Valkey Streams, including client and server resource cost.
It includes a runnable demo and [resource report](../archive/messaging-backend-evaluation.md).
The SDK now provides an explicitly constructed [embedded broker](../sdk/messaging.md)
through backend-neutral `messaging.Broker` and `messaging.Agent` interfaces:

```sh
go run ./sdk/examples/messaging
```

The [example](../../sdk/examples/messaging/main.go) covers direct publication, non-draining
inspection, failed/successful saves, named broadcasts, membership, and owner deletion.
SDK hosts opt in to messaging explicitly. The [Code broker](broker.md)
supports direct inboxes and shared channels for Code backends that connect over
a private Unix socket or authenticated HTTPS. See the [historical Garden resource report](../archive/zengarden-channels-evaluation.md) for earlier measurements.

The subsequent [integrated SDK resource evaluation](../archive/zengarden-integrated-evaluation.md)
evaluates 792 valid macOS/Linux trials with providers, histories, tools and real
delivery. Delivery formatting allocates substantially less. The permanent suite
now flags clients above a 32 MB RSS target; Zenloop has no process RAM cap.
The [channel contracts](../sdk/messaging.md)
describe the standalone broker's current behavior.

### Edit the working context

Agents keep their current messages in a private doubly linked list. IDs remain
stable across moves; removed messages are released rather than retained in RAM.
`History()` now returns the current committed conversation even during a task.
Use `ContextWindow()` for an immutable ordered view with IDs. Iterate with `All()`
or inspect with `Len()` and `At()`. Use an explicit `Input()` construction value
when editing; see the [immutable model API](../sdk/immutable-model.md).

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
.zenloop/
    config.yaml
    agents/
        reviewer.md
.agents/
    skills/
        coding-guidelines/
            SKILL.md
```

`.zenloop/config.yaml` separates construction-time `session` settings, inherited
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

`.zenloop/agents/reviewer.md` uses YAML frontmatter and a Markdown prompt body:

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
Go example](../archive/agent-definition-plan/03-harness-discovery.md#go-construction-and-customization).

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

See [MCP configuration](mcp.md) for server setup and [offline execution tools](#offline-execution-tools) for placement. The SDK remains Go-first, explicit, and independent of YAML discovery.

The file-independent Go configuration API is documented in [configuration](configuration.md).
`codeyaml` denotes `github.com/tfukaza/zenloop/code/yaml`; only this optional adapter loads files.

## Offline execution tools

Pass `--tool-container IMAGE` to `zlc`, `zlc run`, or `zlc serve` to run
execution tools in a managed Docker container. Each top-level session or run
gets its own writable project mount. Forks, team members, workflow steps, and
model-launched child runs share their owning scope. Offline mode uses
in-process messaging. Host-side settings inspection reports the effective
placement and saved sessions require the same image on resume.

See [managed offline tool containers](deployment-container.md#managed-offline-tool-containers)
for the image build, credentials, and stdio MCP configuration.
