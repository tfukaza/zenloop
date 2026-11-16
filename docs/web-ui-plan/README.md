# Zenloop UI prototype

The optional SolidJS SPA is launched by `zlc-ui`. A project is a canonical local
directory, with one supervised `zlc serve` process hosting multiple independent
SDK sessions. The supervisor remembers project paths; sessions remain in RAM
until their project worker exits. Browser refresh/disconnection does not stop work.

## Implementation phases

1. SDK: stable operation identities, read-only queued messages, committed-state
   subscriptions, and retained background-work lookup.
2. Coding worker: version-1 HTTP API for independent sessions, agent histories,
   message admission and receipts, task cancellation, background results, and SSE.
3. UI: project registry and worker supervision, authenticated local routing, and
   the SolidJS conversation workspace with selected-agent drafts and queue display.

See the `ui` package README for build and usage instructions. These decisions
supersede the earlier phase documents' single-workspace backend and broader UI.

## Boundaries

- Existing `.agent/` configuration and credential sources configure each new session.
- Sessions share project files, without write coordination or automatic worktrees.
- Provider credentials stay in workers; browser-facing DTOs exclude credentials
  and native provider replay data.
- Workers and the browser server bind to loopback and authenticate independently.
- Notifications invalidate snapshots; they are not a replay log. Reconnection
  refreshes authoritative state without retrying message submission.
- Completed agents remain available. Stopping tasks does not delete agents.
- Project shutdown ends its sessions; worker crashes do not replay messages.
- The interface focuses on conversation, tools, and agents rather than editing,
  file browsing, diffs, or independent terminal execution.

## Deferred work

Garden communication, containers, remote hosting, multiple users, session restore,
queue editing/withdrawal, agent deletion controls, runtime settings editing,
background cancellation controls, token/stdout streaming, and Markdown rendering.
The older phase documents retain detailed future design ideas, not current APIs.

## Validation

Use deterministic fake models and gated tools. Review tests before production
coding, then independently review implementation. Verify independent histories,
queue order, retained outcomes, browser reconnection, stale-response rejection,
project process isolation, lifecycle cleanup, authentication, safe text rendering,
and production builds without a Node runtime. No paid model calls are required.
