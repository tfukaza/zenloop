# ZenLoop Code Phase 1: persistent agents, teams, and workflows

Status: near-final working draft, 2026-11-16. Implementation is not requested by
this document. Update this plan as decisions are refined; unresolved details are
listed explicitly below.

This expands Phase 1 of the [Code and desktop roadmap](zenloop-code-desktop-plan.md).
Phase 2 remains a macOS-first native conversation workspace using
[go-gui-org/go-gui](https://github.com/go-gui-org/go-gui).

## Backend implementation progress

The CLI and worker share MCP snapshots and durable conversation restore.
Durable agents support opt-in hibernation, and host and model callers can fork
conversations. Code discovers named agent, team, and workflow definitions.
Standalone runs execute agents and teams, and the typed Go client covers the
worker's conversation API and SSE invalidations.

Structured workflows execute from the CLI and the authenticated worker. Code
keeps run history and idempotency claims in the project JSONL journals.
Interrupted runs retain their results for inspection, with a new submission
required to start work again.

Agents can call approved teams and workflows with foreground or background
execution. The CLI, worker, and Go client expose credential status and effective
settings, and workers can reload agent settings from YAML.

Managed offline tool containers are available for standalone and hosted sessions
and runs. Desktop work is on hold while the backend is being completed.

## 1. Product model and agreed boundaries

- A project is a canonical directory. A project backend hosts multiple sessions
  with independent conversations and a shared project filesystem.
- Each session has a root agent and can contain spawned agents, forks, teams,
  and workflow runs. Completed agents remain idle and available for follow-ups;
  successful completion does not implicitly delete them.
- Agents in different sessions hosted by the same project backend can discover
  and message each other. Discovery does not grant access to their histories.
- Headless execution is a first-class integration for other coding agents. A
  caller can supply a definition file and assignment, run a named agent, team,
  or workflow to completion, and consume its result without interactive setup.
- Standalone headless runs are logically isolated from other harness sessions.
  Joining an existing project backend requires explicit connection details.
  Sharing a directory alone does not connect separate backend processes.
- Containers are **off by default**. Logical isolation does not imply filesystem
  or process isolation. Optional container placement is described below.
- Retain authenticated HTTP and SSE for external clients, plus a reusable Go
  client. Backend processes exchange agent messages only if they explicitly
  connect to the same Code broker.
- Updates expose committed state; token streaming is deferred. No always-on
  daemon, remote hosting, editor, diff browser, or interactive terminal is required.

## 2. Project-wide messaging and the Code broker

The SDK provides an in-process broker for bounded inboxes and named channels.
Each project backend owns one broker and shares it across hosted sessions.
Session shutdown unregisters that session's agents. Backend shutdown releases
its broker.

- An operator can run [`zlc-broker`](../public/code/04-guides/03-message-broker/01-run-the-message-broker.md) and explicitly join it
  from multiple Code backends. Valkey belongs to the separate Code broker module.
- Each backend lists its own agents, including agent ID, session ID, parent ID,
  role, status, and residency. Joined backends communicate through shared named
  channels or known agent IDs. Their directories and histories remain local.
- Preserve sender identity, admission receipts, queue bounds, ordered delivery,
  nondraining inspection, and lifecycle cleanup.
- Hibernated agents remain addressable. Messaging cannot reopen closed, deleted,
  failed, or explicitly stopped agents.

## 3. Images, persistence, and idle-agent hibernation

### Images

Carry existing ordered image content through headless input, API requests,
conversation inspection, tool results, and saved conversations. Model image
input remains explicitly toggleable and default-off. Preserve original content
when image input is disabled, using the existing request-projection behavior.

### Persistent conversations

- Share restore between the CLI and backend. Keep JSONL diagnostic transcripts
  separate from durable session journals.
- Preserve identities, agent relationships, effective configuration, conversation
  order, compaction state, image content, compatible provider replay data, and
  retained execution outcomes.
- Persist configuration bindings needed to reconstruct Code-managed clients,
  tools, skills, and MCP connections. Keep credentials in existing credential
  mechanisms; do not serialize running processes, Go callbacks, or live clients.
- Keep one versioned JSONL journal per session under the private user state
  directory. Use one process owner per canonical project. Commit related state
  changes in one synced record. Recover an unterminated final line and report
  malformed complete records, unsupported versions, and failed saves.
- After restart, mark unfinished work and acknowledged queued input interrupted.
  Keep the receipts and input inspectable. Explicit continuation starts new work
  from the last complete tool boundary.
- Save hosted sessions by default. Standalone saving is opt-in. List and
  explicitly restore sessions from the CLI and worker HTTP API.

The CLI and worker use one configuration snapshot to connect MCP, bind the
session, and capture its recipe. Restore resolves credentials from the current
configuration and verifies the saved server identities before connecting.
Agent reload retains its existing MCP connections.

### Hibernation

Separate execution status (for example running or idle) from residency (loaded
or hibernated). Saving an idle agent to disk does not delete or close it.

- Support a configurable idle timeout. Default: automatic
  hibernation remains disabled until configured.
- Unload only at a safe boundary without active execution or state mutation.
  Commit a valid checkpoint before releasing heavyweight state.
- Keep lightweight routing and agent metadata resident. Messages or explicit
  assignments coordinate one restoration, then enter normal delivery/scheduling.
- Queue messages arriving during unload/load transitions. A failed save leaves
  the agent loaded; a failed restore reports an error without dropping messages.
- Listing agents does not hydrate conversations. Reading saved history must not
  start model execution.
- Audit histories, task/result handles, images, observers, and other references:
  writing a checkpoint alone does not free memory while payloads remain reachable.
- Reuse conversation restoration machinery. Measure retained heap, actual process
  memory, checkpoint size, and wake latency; do not promise immediate RSS reduction.

## 4. Spawn and self-fork

Spawning creates a conversation from an agent definition. Forking creates a new
conversation from an existing agent's configuration and history.

- A fork is a child of the caller, with a new identity,
  independent inbox, and independent subsequent execution/configuration.
- Fork at a complete model/tool boundary. The model-facing fork must not copy
  an unfinished tool invocation into the child's history.
- Share immutable message and image payloads, but give each branch its own
  editable conversation structure.
- Compaction, replacement, deletion, and reordering affect only that branch.
  Compaction must detach/replace its own history structure and summary while
  leaving other forks unchanged; unchanged immutable payloads need not be copied.
- Do not copy pending messages, running tools, descendants, or task ownership.
- Forking does not copy the filesystem. Agents share their execution scope's
  workspace; separate workspace placement is a distinct option.
- The host API prepares an idle fork. Opt-in model-facing forks supply an
  assignment and start asynchronously.

## 5. Declarative agents, teams, and workflows

### Definition model

Use YAML for v1, building on existing agent configuration and Markdown agent
definitions. TOML is deferred. Support project definitions and an explicitly
supplied standalone definition file using the same underlying model.

- Agent definitions specify instructions, model, tools, skills, and limits.
- Team definitions specify a lead and named member roles.
- Workflow definitions specify runtime-enforced control flow and result handling.
- Resolve definition references relative to their declaring file; resolve coding
  tools against the explicitly selected project/workspace directory.
- Validate names, references, schemas, capabilities, and composition cycles before
  starting work. Snapshot definitions and inputs for each run; edits affect later runs.

### Teams

- A direct team invocation uses a declared lead. The runtime creates declared
  members and supplies their identities; launching required members must not
  depend on the lead remembering to spawn them.
- Members coordinate through ordinary direct messages and channels.
- Proposed completion: retain the lead's result and finish after participating
  work settles. Keep agents idle for follow-up work unless explicitly disposable.

### Workflows

- Use structured sequence, parallel, conditional, and bounded repeat-until blocks.
  Arbitrary dependency graphs and embedded scripting languages are deferred.
- Steps invoke agent assignments, teams, or reusable workflows. Direct shell/tool
  steps are deferred; agents use their configured tools normally.
- Pass named inputs and structured outputs explicitly. Proposed conditions use
  output-field comparisons and all/any composition, rather than arbitrary code.
- The runtime enforces sequencing, parallel joins, required steps, and loops.
  An LLM cannot bypass a required review by declining to spawn its reviewers.
- Roles declare fresh versus retained agents. Proposed default: fresh; the
  implement/review example explicitly retains its implementer and uses fresh
  reviewers each round.
- Loop completion uses structured reviewer verdicts. Require an iteration limit.
  Proposed example rule: every required reviewer must approve; otherwise findings
  become input to the next implementation round.
- Distinguish requests for changes from execution errors. Proposed failure policy:
  stop on execution failure, cancel active sibling work, retain completed outputs,
  and do not retry automatically. Exhausting the loop limit is unsuccessful.
- Nested invocations share execution limits and cancellation ownership. Reject
  cyclic definition references.

Canonical example: implement an assignment, run three reviewers in parallel from
different perspectives, gather structured findings, revise, and repeat until all
required reviewers approve or the iteration limit is reached.

### Research informing the design

[Jenkins Declarative Pipeline](https://www.jenkins.io/doc/book/pipeline/syntax/)
provides structured stages, parallel branches, conditions, and execution policies.
[GitHub Actions](https://docs.github.com/en/actions/reference/workflows-and-actions/workflow-syntax)
uses named jobs and dependency relationships, with
[reusable workflow inputs/outputs](https://docs.github.com/en/actions/how-tos/reuse-automations/reuse-workflows).
We chose structured blocks for v1 to make iterative agent workflows readable.
Follow the separation of parsing, validation, and execution illustrated by the
[Jenkins implementation guide](https://github.com/jenkinsci/pipeline-model-definition-plugin/blob/master/DEV_GUIDE.md).
These references inform the design; ZenLoop is not implementing either syntax.

## 6. Optional container execution

Containers are opt-in, including for headless runs. Make it straightforward for a
developer to place a session, headless agent run, team, or workflow inside its own
container and restrict its filesystem to the project or explicitly allowed paths.

- The agent loop and provider credentials stay on the host. File access, shell
  and Python execution, stdio MCP, and extensions run in the tool container.
- The participants in a team or workflow share its tool container. An approved
  model-launched run shares the caller’s container.
- Host configuration controls allowed mounts and execution placement. Do not
  expose arbitrary container flags or host management sockets to model output.
- All file operations, including read/write/edit/search, shell/code execution,
  and custom tools, must honor the selected boundary.
- Container mode must not silently fall back to host execution when unavailable.
- Keep run-scoped messaging local to its agent-host process. Container placement
  uses the local broker for isolated headless runs.
- Filesystem changes reach only explicitly writable locations. Tools write
  directly to the mounted project.

The current [isolation architecture](isolation-architecture.md) and
[whole-Code container example](../public/code/04-guides/04-deployment/02-container-deployment.md) are implementation inputs,
not evidence that the requested launcher and boundary already exist.

## 7. CLI, API, and observability

- Support definition file, named agent/team/workflow, project directory, structured
  inputs, optional backend connection, and opt-in execution placement.
- Another coding agent can start a run and wait for a final result without human
  approval or setup flows during execution. Missing configuration fails clearly.
- Proposed machine mode: final JSON on stdout, diagnostics on stderr, and distinct
  exit outcomes for success, unsuccessful completion, failure, and interruption.
- Keep the existing one-shot workflow available. Expose definition discovery,
  start/inspect/wait/cancel, and saved-session continuation through API/Go client.
- Expose permitted team/workflow invocation and self-forking to models through
  configured tools; enforce capabilities outside model output.
- Retain run IDs, step/iteration outcomes, participating agents, and partial
  results. Reconnect by reading authoritative state, never by resubmitting work.
- Expose configured model choices, effective settings, and credential availability
  without secret values. Apply supported updates at existing runtime boundaries.

## 8. Implementation sequence and acceptance

1. Share messaging and the agent directory across hosted sessions. Replace the
   Garden prototype with the optional Code broker.
2. Add durable conversation restore and stable identity handling, then hibernation
   and fork isolation using the same immutable content/checkpoint foundations.
3. Add validated YAML definitions, lead-coordinated teams, and structured workflow
   execution with bounded loops and declared agent reuse.
4. Complete CLI/API/Go-client integration, image input, and optional container
   placement; document lifecycle and failure behavior.

Use deterministic fake models and gated tools; paid model calls are unnecessary
for functional acceptance. Cover:

- Cross-session discovery, direct messaging, channel fanout, capacity, and cleanup
  within one project backend. Separate backends exchange messages only when they
  explicitly join the same Code broker.
- Closing one session leaves other sessions' communication working.
- Restoration of agent relationships, images, compaction, and compatible replay;
  interrupted work is visible and never automatically re-executed.
- Hibernate/message races, coordinated restoration, failure retention, and
  measurable release of heavyweight references.
- Fork independence under append, compaction, context editing, and deletion.
- Runtime-created team members and deterministic sequence/parallel execution.
- Three-reviewer loops: all approve, changes requested, invalid output, execution
  failure, iteration exhaustion, nested composition, and cancellation.
- Equivalent standalone CLI and API outcomes, structured results, and reconnects
  without duplicate submissions.
- Default execution requires no container runtime. Opt-in container execution
  covers all tools, restricts filesystem access, and fails without host fallback.
- SDK and CLI builds stay independent of desktop dependencies. Code owns
  session journaling, and the separate Code broker module owns Valkey.

## 9. Details to settle before implementation

This is an iterative draft, not a claim that every interface is finalized.

- Final YAML file locations/schema, input/output bindings, condition syntax,
  model-facing tool names, CLI spelling, and API routes/version changes.
- Team completion semantics when members remain active after the lead finishes.
- Confirm the proposed fork relationship, snapshot boundary, and invocation API.
- Interrupted workflow continuation semantics.
- Hibernation default/timeout, eligibility, retained-handle behavior, and memory
  budgets. Runtime bindings that cannot be reconstructed must fail explicitly.
