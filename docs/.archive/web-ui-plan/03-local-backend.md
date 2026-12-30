# Phase 3: persistent local HTTP backend

Status: planned. Depends on phases 1 and 2. [Plan index](README.md).

## Runtime organization

Add `zenloop serve --cwd PATH --listen 127.0.0.1:PORT` as an optional coding-harness
command. Reject non-loopback addresses for this version. Keep `zlc`
one-shot. Add the server in `internal/webconsole`; SDK imports remain independent.
Use `net/http`, `encoding/json`, and the standard library for transport.

`Server` owns HTTP admission, SSE clients, and shutdown. `ChatManager` owns an
in-memory map keyed by `sdk.Session.ID`, plus one service-context-owned session
subscription per chat. Each chat holds its session and operation receipts; no
global conversation is shared between chats. Keep transport DTOs and error
mapping separate from SDK-owned values.

Use the shared typed `code.Config` / `recipe.AgentConfigUpdate` APIs. The optional
`code/yaml` adapter loads initial file configuration before `code.BindSession` and `sdk.NewSession` with the server lifetime
context. Never use `r.Context()` as a session's backend context. Commands may use
request contexts for admission, but accepted work outlives disconnected requests.
Server shutdown cancels sessions and joins session cleanup and owned HTTP workers.

Chat creation uses the existing `.agent/` configuration and host credential
sources. Working-directory selection is server-owned. Do not expose credentials,
Go callbacks, model implementations, or opaque provider replay data in JSON.

## HTTP interface

Use `/api` endpoints and explicit snake_case DTOs; do not serialize SDK runtime
structs directly. JSON decoding rejects unknown fields, trailing values, and
oversized requests. Operation admission returns `202` with an operation ID,
meaning accepted, not necessarily still pending or already applied.

| Endpoint | Behavior |
| --- | --- |
| `GET /api/chats` | Chat IDs, root names, and closed/activity summaries. |
| `POST /api/chats` | Create an idle session; return chat and root-agent IDs. |
| `POST /api/chats/{chat}/close` | Stop admission and asynchronously close the session; retain inspection state in RAM. |
| `GET /api/chats/{chat}` | Agent tree, task/work summaries, and lifecycle state; omit full conversations. |
| `GET /api/chats/{chat}/agents/{agent}` | Current definition display fields, context messages with IDs, and queued messages. |
| `POST /api/chats/{chat}/agents/{agent}/messages` | Admit `{text, urgency}` via `Submit`; return receipt. |
| `POST /api/chats/{chat}/agents/{agent}/start` | Explicit start with `{text}` for an idle or stopped agent; return task ID. |
| `PATCH /api/chats/{chat}/agents/{agent}/messages/{operation}` | Replace queued text with `{text}`. |
| `DELETE /api/chats/{chat}/agents/{agent}/messages/{operation}` | Withdraw a pending user message. |
| `GET /api/chats/{chat}/operations/{operation}` | Admission/application outcome and associated task ID when available. |
| `POST /api/chats/{chat}/tasks/{task}/cancel` | Request task cancellation; keep session and agent. |
| `GET /api/chats/{chat}/work/{work}` | Background status and terminal output/error when available. |
| `POST /api/chats/{chat}/work/{work}/cancel` | Request cancellation through the retained handle. |
| `DELETE /api/chats/{chat}/agents/{agent}` | Accept recursive agent deletion; asynchronously join cleanup. |
| `PATCH /api/chats/{chat}/agents/{agent}/parameters` | Queue model, static prompt, or execution-limit changes. |
| `GET /api/events` | One SSE invalidation stream for all chats. |

Retain all pending HTTP receipts and at most the most recent 256 terminal receipts
per chat. Resolving an operation means applied or rejected/withdrawn, not task
success. An expired receipt returns 404 without claiming the operation never ran.
Receipt-wait workers use service contexts and are joined at shutdown. Do not
automatically retry mutating HTTP requests after an ambiguous disconnect; this
version does not add idempotency-key storage.

Use 404 for unknown IDs, 409 for busy/failed/closed/deleted admission and a message
no longer queued, 429 for runtime queue/work capacity, and 400 for invalid input.
Return an error code plus display text, rather than JSON-encoding `error` values.
Closing/deleting returns acceptance immediately; snapshot status tracks completion
and exposes cleanup failure independently of task results.

Task cancellation currently rejects remaining local operations and pauses automatic
continuation. The UI uses explicit `start` for the next message to a stopped agent,
after the prior task has finished. Failed agents remain inspection-only. Do not
silently restart failed agents or replace their conversations.

## Configuration and model binding

Decode transport DTOs into the shared Go configuration types and call
`code.ApplyAgentConfig` or the SDK update APIs. The server owns JSON decoding;
the SDK and coding harness remain HTTP-independent. Reuse registered named
catalogs, validation, provider option binding, and application receipts rather
than duplicating them in handlers. Extend the parameter endpoint to support tool,
skill, subagent, execution, policy, and explicit compaction replacement updates.
Expose effective configuration and available metadata without credentials,
callbacks, or provider replay state. See [configuration APIs](../../public/code/03-reference/02-project/01-project-configuration.md).

Configuration-only updates do not start inference. Idle updates can resolve
without an associated task. Active default updates apply at a safe turn boundary.
Startup-only session resources cannot be changed through this endpoint.

## Live updates and reconnection

- An SSE client registers before receiving `ready`. On every connection or
  reconnection, the browser refetches chat summaries and its selected chat/agent.
- Session notifications produce `changed` events carrying only `chat_id`.
  Chat creation, receipt resolution, and cleanup errors also invalidate that chat.
- No event replay log or revision protocol is needed. A bounded per-client queue
  holds at most 64 invalidations. If it fills, disconnect the slow client; its
  reconnect performs full refresh. Use write deadlines and periodic SSE comments
  to detect broken connections; neither affects agent lifetime.
- Register then fetch prevents a gap between snapshot reads and subscription.
  Clients allow one refetch per resource at a time and schedule another if a
  notification arrives during a read. Ignore stale responses after selection changes.

Example browser-facing command:

```ts
const response = await fetch(`/api/chats/${chatId}/agents/${agentId}/messages`, {
  method: "POST",
  headers: { "Content-Type": "application/json" },
  body: JSON.stringify({ text: "Explore simpler alternatives.", urgency: "urgent" }),
});
const receipt = await response.json(); // operation_id on successful admission.
```

Serve production UI assets and API from one origin. Validate Host against the
configured listener and check browser mutation origins; do not enable permissive
CORS. Use an unguessable host-session cookie established by a one-time startup
bootstrap URL, with HttpOnly and SameSite=Strict. Strip the bootstrap token by
redirect and disable caching/referrers on bootstrap responses. This protects the
local shell-capable service from unrelated websites; it is not multi-user auth.

## Concrete tests and acceptance

Use `httptest` with real SDK sessions and fake models, and exercise the HTTP boundary:

- Two chats retain different histories and agents while sharing the configured
  workspace. Disconnect the submitting request and SSE client; admitted work
  completes, then a new client reads its result.
- Submit/edit/withdraw through HTTP and assert actual model requests. After a
  claim race, return 409 and never report an unapplied edit as successful.
- Stop a task without closing its chat, explicitly start another task, and verify
  the old conversation survives. Closing one chat does not stop another.
- Inspect/cancel a background tool and child task, distinguish cancellation from
  deletion, and preserve previously returned task/work results after agent deletion.
- Connect around a concurrent commit and refetch on `ready`; no committed change
  is permanently missed. A slow SSE client cannot block tasks or other clients.
- Reject invalid JSON, oversized bodies, cross-chat IDs, invalid origins/hosts,
  missing host-session authentication, unsupported providers, and invalid patches.
  Inspect responses to ensure no secrets or native replay data are exposed.
- Verify partial parameter updates, receipt eviction semantics, closed-chat
  inspection, cleanup error reporting, and shutdown worker cleanup.

Run backend and SDK integration race tests, vet, existing CLI tests, and vendor
build checks. No extra database, messaging server, or Node runtime is required.
