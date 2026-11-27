# Zenloop Code: daily-use backend and native desktop app

Status: planned. This document records the agreed direction; it does not authorize or claim implementation.

## Direction

Develop this in two phases. Zenloop Code remains usable headlessly; the desktop
app becomes a client of its supported backend API.

Use authenticated loopback HTTP and SSE for both web integrations and desktop
IPC. Keep the existing browser UI temporarily as a reference client, then retire
it when the desktop app ships. This supersedes the browser product direction in
[the earlier web UI plan](web-ui-plan/README.md); its existing implementation is
the starting point.

## Phase 1 — Make Zenloop Code ready for daily use

The [near-final Phase 1 working draft](zenloop-code-phase-1-plan.md) expands and
supersedes this section where details differ. It covers persistent/hibernated
agents, image support, forks, project-wide in-process messaging, removal of Garden,
declarative teams/workflows, and optional container execution. Containers remain
off by default. Open interface and placement decisions are recorded in that draft.

- Establish a documented, versioned backend contract and reusable Go client.
  Build on `zlc serve`, existing session APIs, operation receipts, and SSE
  notifications.
- Support creating, listing, inspecting, continuing, and closing conversations;
  sending messages to root and child agents; inspecting queues and tool results;
  and cancelling active tasks or background work.
- Add durable session restoration shared by the CLI and backend. Preserve agent
  relationships, conversation context, compaction state, images, and provider
  replay information needed to continue.
- Persist credentials separately using existing credential mechanisms. Restoring
  a session reconnects configured clients and MCP servers; it does not restore
  running processes.
- Record interrupted work explicitly. Never automatically resubmit messages,
  rerun tools, or resume execution after restart. Continue only on a new client
  request.
- Add CLI commands for listing and continuing saved conversations. Preserve the
  existing one-shot headless workflow.
- Expose configured model choices, effective session settings, configuration
  errors, and credential availability through credential-free API responses.
  Apply supported setting changes through existing runtime update boundaries.
- Provide committed conversation and activity updates. Keep notifications as
  invalidations followed by authoritative reads; reconnecting must not duplicate
  submissions.
- Document startup, authentication, shutdown, errors, and protocol compatibility.
  Provide a small headless client example.

Persistence will use versioned local records with atomic checkpoints and
single-writer ownership. A failed save must be visible; unsupported saved-state
versions must fail clearly.

## Phase 2 — Native conversation workspace

Build a macOS-first app using
[go-gui-org/go-gui](https://github.com/go-gui-org/go-gui).

- Provide project navigation, saved conversations, root and child agent
  conversations, queued messages, tool activity, cancellation, and session
  settings.
- Render readable conversation content, including Markdown and expandable tool
  results.
- Use the Phase 1 Go client and backend contract. Keep agent execution and
  credentials in Zenloop Code.
- Supervise one worker per open project, with multiple sessions per worker.
  Quitting the app stops its workers; reopening restores saved conversations
  without restarting work.
- Present startup failures, interrupted work, configuration problems, and
  restoration errors directly in the workspace.
- Package the app with its compatible backend executable. Isolate desktop
  dependencies so ordinary SDK and CLI builds remain independent of the GUI.
- Retire the bundled browser application while retaining the supported HTTP/SSE
  API.

## Validation and acceptance

- Continue a saved conversation after a clean restart, preserving context and
  agent relationships.
- Recover from a crash with interrupted work identified and no automatic tool
  execution.
- Verify independent sessions, durable message admission, cancellation,
  reconnect behavior, and worker shutdown.
- Verify restoration preserves images and compatible provider replay data
  without exposing credentials through the API.
- Exercise desktop project opening, conversation switching, sending,
  cancellation, restart, and backend failure using deterministic fake models.
- Confirm SDK and CLI builds remain usable without desktop dependencies.

## Defaults and boundaries

- Local, single-user operation; app-managed workers.
- Committed updates only; token streaming is deferred.
- macOS first, with portable backend and client interfaces.
- Conversation workspace; file editing, diff browsing, and interactive terminals
  are deferred.
- No daemon, remote hosting, automatic worktrees, or required human approval
  flows.
- Existing image support remains default-off.
