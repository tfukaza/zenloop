# Phase 4: SolidJS agent console

Status: planned. Depends on phase 3. [Plan index](README.md).

## Screen and components

Create a TypeScript SolidJS application in `ui/`, built with Vite. Use Solid's
built-in stores and ordinary CSS; no additional state-management framework,
component suite, SSR server, or client-side router is required for this version.

- `ChatSidebar`: create/select chats and explicitly close a chat. Closed chats
  remain inspection-only while the backend process remains alive.
- `AgentTree`: root and retained descendants, parent links, lifecycle status, and
  selection. Selecting a child opens that child's own conversation and composer.
- `Conversation`: messages keyed by SDK message ID, assistant text, readable
  reasoning summaries when present, tool arguments, tool results, and errors.
  Render text as text initially, including code; do not inject generated HTML.
- `Composer`: explicit message target and send status. Normal send uses the
  queue; stopped agents use explicit start once cancellation has settled.
- `PendingMessages`: effective queue ordering, edit-in-place, and withdrawal.
  An already-claimed conflict refreshes state and explains that editing is too late.
- `BackgroundPanel`: directly invoked work for the selected agent, with an option
  to inspect all work in the chat; status, result, and cancel controls. Navigate
  from a child task to its agent conversation.
- `AgentSettings`: current model, static prompt, execution limits, and read-only
  selected tools, skills, and subagent definitions. Writable fields use the phase 3
  parameter patch; show pending versus applied changes. Explain callback prompt
  precedence when a custom callback is installed.

No file tree, diffs, patch review, editor, terminal emulator, or repository viewer.
The console displays returned tool output, including shell output, as conversation
content. It does not provide an independent shell execution interface.

## State and API organization

Keep `api.ts` for typed HTTP calls and response/error decoding, `session-store.ts`
for snapshots/selection/refetch ownership, and components for rendering and local
interaction. Define explicit TypeScript DTOs matching the small HTTP contract;
this version needs neither schema generation nor a generated SDK.

Use `createStore` for chat/agent/work state and `reconcile` keyed by stable IDs.
Only fetch full conversation/queue details for the selected agent; chat invalidation
refreshes small summaries and the selected detail, not every agent's full history.
Keep one application-level EventSource rather than one connection per component.

```ts
import { createStore, reconcile } from "solid-js/store";

const [state, setState] = createStore({
  agents: [] as AgentDTO[],
  messages: [] as ContextMessageDTO[],
  queued: [] as QueuedMessageDTO[],
});

function applyAgentSnapshot(snapshot: AgentDetailDTO) {
  setState("messages", reconcile(snapshot.messages, { key: "id" }));
  setState("queued", reconcile(snapshot.queued_messages, { key: "id" }));
}

const events = new EventSource("/api/events");
events.addEventListener("ready", refreshVisibleState);
events.addEventListener("changed", onChatInvalidated);
// Close EventSource and abort outstanding reads when the application is disposed.
```

Helpers above are application functions, not additional Solid APIs. Pair refresh
requests with selection identity and cancellation so a slow old request cannot
replace the newly selected agent's messages. Maintain a trailing dirty flag when
notifications arrive during an in-flight fetch.

Pending queue rows come from server snapshots. Preserve an unsaved edit draft
locally, but never present it as accepted until PATCH succeeds. If the row disappears
while editing, keep the draft available to copy into a new message. Successful
withdrawal removes the pending row; do not add a user message to retained history.
Messages claimed but not yet inserted are tracked through receipts, avoiding
duplicate optimistic history bubbles or falsely reporting them as withdrawn.

When disconnected, preserve readable state and drafts, show connection status,
and disable mutations until synchronization succeeds. Reconnection refetches
authoritative state. Do not automatically resend mutations whose outcome is unknown.
Separate network failures, operation rejection, task failure, and cleanup failure.

## Agent and tool behavior

Show running/idle/stopped/failed/deleting from SDK snapshots. A completed task is
not a deleted agent. Background work may continue while its invoking agent is idle;
completion can add history and wake that same agent later.

Stop acts on a task or background invocation; delete acts on an agent subtree;
close acts on a whole chat. Label these separately and explain destructive scope
before recursive agent deletion. Deleting a selected child falls back to the root;
deleting the root leaves an inspection-only chat with retained task/work results.

Foreground tool calls are rendered from retained assistant/tool batches. Their
results appear when the complete batch is retained; do not claim precise per-call
running/finished state during an incomplete batch. Background statuses come from
retained work snapshots. Token-level and stdout streaming remain deferred.

## Packaging and acceptance tests

Use Vite's API proxy during development. Produce static assets with `npm run build`.
Add a documented web build command that stages the output for `go:embed`; compile
the embedded asset handler only with `zenloop_web`. Ordinary SDK/CLI builds require
no Node installation or staged UI assets. A CLI built without this tag reports how
to build the web command if `serve` is requested. Keep the vendor build matrix intact.

Design tests before UI implementation using a scripted HTTP/SSE fixture, then add
a small real-backend end-to-end suite with fake models. Use Solid Testing Library
with Vitest for behavior tests and Playwright for browser integration; keep these
as UI development dependencies and review their official upstreams when pinning.

- Submit to the selected root or child and verify target identity. Switch chats
  during a slow read without leaking one conversation into another.
- Edit and withdraw queued messages; cover claimed-message conflict, rejected edit,
  unchanged draft on failure, and one history entry after application.
- Show background work finishing after the original task ends, automatic history
  delivery, child cancellation leaving an idle/stopped agent, and explicit deletion.
- Refresh/reconnect during a gated task; same chat/agent IDs and eventual result
  remain visible. Distinguish backend restart from browser reconnection.
- Preserve drafts through invalidation/disconnection, expose accessible field
  labels and keyboard actions, and render tool/model text without executing HTML.
- Verify partial parameter changes and queued/applied feedback without overwriting
  omitted fields. Read-only and callback-controlled settings remain clear.
- Build and serve the production bundle without a Node runtime; check authenticated
  same-origin API/SSE behavior and both web-enabled and ordinary vendor builds.

Acceptance is an agent-focused console that manages multiple live chats, retained
agents, editable queues, and background work without turning Zenloop into an IDE.
