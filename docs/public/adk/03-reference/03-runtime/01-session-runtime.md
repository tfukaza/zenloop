---
slug: sdk/runtime
api: sdk
aliases:
  - session-agent-design
  - sdk/guides/sessions
---

# Session runtime

`sdk.NewSession` validates an `Agent` definition and its reachable subagent definitions, then creates an idle root session. Each session owns its resolved configuration and conversation history. Related sessions share runtime resources such as work limits, messaging, and any configured workspace.

## Session APIs

| Operation | Behavior |
| --- | --- |
| `sdk.NewSession` | Validates the agent definition and creates an idle root session. |
| `Start` / `Submit` | Starts an assignment or queues input for a busy agent. |
| `Wait` / `Close` | Waits for a result or requests shutdown and joins cleanup. |
| `History` / `EditContext` | Inspects messages or edits the working context. |
| `Update` | Submits a configuration change. |
| `PrepareChildren` | Creates child sessions for explicit starts. |

## Definition ownership

The ADK snapshots the definition graph once per unique definition, preserving shared references and cycles. Changing the source definition after construction has no effect. Use `Session.Update` to change the running configuration or `AgentCallbacks.Configure` for a single turn. The application keeps ownership of model and tool implementations and any state captured by callbacks. Synchronize access when sharing them.

Each declared child needs a model, name, and description. Sibling names must be unique. `Session.Subagents` reports direct child definitions. `Session.Agents` returns snapshots of the current session and its retained descendants.

## Task lifecycle

`Session.Start` admits an assignment and records it as a user message. A task may include several turns. Each turn makes a model call and runs any foreground tools requested by the response. Each session runs one task at a time. Use `Session.Submit` to queue input while it is busy.

`Session.PrepareChildren` creates children for the host to start explicitly. Each call to `Start` runs the addressed session. The model-facing `spawn_agent` tool creates and starts a child in the background. Each child keeps its own history.

`Session.Wait` returns the target's latest result once its subtree settles. Canceling the wait context ends only that wait. `Session.Cancel` closes admission and requests shutdown. `Session.Close` also waits for subtree cleanup. Closing the root releases shared resources.

`Session.Snapshot().State` is the lifecycle state for the session and its active task. See [agent states](../../02-architecture/01-overview/01-agents.md#agent-states) for all values. `Session.Stop` ends the active task and leaves the session stopped until an explicit `Start`. The host can edit the conversation or update configuration while stopped. Finishing an edit leaves the session stopped.

`AgentSnapshot.Activities` reports operations that can overlap. A running task can read its inbox at a delivery boundary. A host can also peek at the inbox during a model call, so a snapshot can show both inbox and model activity. Each kind appears once, in sorted order. Use `Session.Observe` to be notified when a snapshot may have changed.

The task receipt records the result and why the assignment ended. Refusal, content blocking, and model or output limits end the attempt and allow a later task. A runtime failure such as a failed checkpoint fences the session in `AgentFailed`.

## Model requests

Before each call, the ADK applies pending configuration, prepares context, computes system guidance, and resolves the tool definitions. `AgentCallbacks.SystemPrompt` replaces static guidance when supplied. A callback can return an empty prompt. An error stops the request. System guidance is sent separately from the user conversation.

The default system prompt contains guidance and the resolved working directory when configured. Native tool definitions are sent separately. Set `AgentParameters.SystemPromptSections` to seed selected catalog facts at startup. The supported sections are `identity`, `agents`, `channels`, `skills`, and `mcp`. When ZenLoop manages tool discovery, it seeds names and short descriptions for deferred tools in suggested mode. A static catalog can be seeded once. Subsequent changes become typed retained records.

The SDK sends these records using the provider's developer or in-conversation system role when supported. Other adapters send labeled user messages. The direct OpenAI GPT-6 Luna adapter can render the startup snapshot and post-compaction baselines in the system prompt. Other adapters keep those snapshots in conversation.

Use `Session.RegisterSystemNotice` for continuously changing state, such as a task's running jobs or countdown. `AgentCallbacks.PrepareContext` can also compute a fresh notice for a single request. See [Agent callbacks](08-agent-callbacks.md) and [Context compaction](04-context-compaction.md).

## History and recovery

`Session.History` returns an immutable snapshot of the working conversation. `Session.EditContext` lets the application edit it while idle. During a model call, the context hooks can edit it before generation. Set `SessionConfig.TranscriptDir` to record original messages and edits for inspection.

Applications can persist checkpoints and use `sdk.RestoreSession` to rebind
saved conversations to agent definitions. A checkpoint records the recoverable
session state and the current or latest task. When recovery finds a running task,
it restores the session to idle and records the interruption. `Session.Wait`
then returns `ErrTaskInterrupted`. An agent stopped before shutdown still
requires an explicit start. A checkpoint with `DeletedAgents` records removal
of the whole subtree in one transition. A metadata update with an empty agent
state preserves the last recoverable state and task receipt.

Every agent checkpoint includes `definition_path`, the sequence of declared
subagent names from the root definition. An empty path selects the root
definition. A fork copies the source agent's settings and definition path at
creation and becomes its child. On restore, a fork uses its own saved binding
when a host provides one. SDK hosts with programmatically changed definitions
can supply a checkpoint binding and a restore resolver to recover those
definitions.

Journals created before this schema change require a new session.

## Workspace

`SessionConfig.WorkingDir` selects the host workspace. Leaving it empty creates a session without a host filesystem. Tools receive the available file view through their tool context. Host filesystem permissions still apply, and the application coordinates concurrent writes.

## Session examples

| What to do | Example |
| --- | --- |
| <span id="observe-progress"></span>Watch a running task | [Observe progress](02-session-lifecycle.md#observe-progress) |
| <span id="inspect-the-conversation"></span>Read the recorded messages | [Inspect the conversation](03-conversation-history.md#inspect-the-conversation) |
| <span id="run-background-work"></span>Track a separate operation | [Run background work](07-background-work.md#run-background-work) |
| <span id="observe-lifecycle-callbacks"></span>Log model and task events | [Observe lifecycle callbacks](08-agent-callbacks.md#observe-lifecycle-callbacks) |
| <span id="update-a-running-session"></span>Apply a runtime change | [Update a running session](09-runtime-configuration.md#update-a-running-session) |
