# Messaging Phase 1A: waiting and ownership audit

This audit covers the production SDK/harness and the isolated messaging prototypes.
It does not claim every timer or blocking syscall is a polling loop.

| Path | Current behavior | Phase 1A result |
| --- | --- | --- |
| `sdk.Session.Start` | Admits a run and starts an owned goroutine; rejects busy agents | Already asynchronous; no status polling |
| `sdk.Task.Wait` / `Done` | Selects on completion and context channels | Event-driven waiting |
| `sdk.toolExecutor` | Bounded workers receive jobs from a channel; completion is joined | Event-driven scheduling; stable result order |
| Context editing and token-count coordination | Completion channels and cancellation | No periodic checks for readiness |
| Model/tool calls | Blocking operations run inside owned run/worker goroutines with deadlines | Compatible with asynchronous execution; no need for a goroutine around every API call |
| Embedded prototype | Checks queue state under a mutex and waits on a notification channel captured under that same mutex | Publication cannot be lost between checking and waiting; no ticker |
| Valkey prototype | Checks pending entries once per requested batch, then blocks indefinitely on new entries | No periodic message reads; canceled before client shutdown |
| Experimental worker control | JSON decoder blocks on stdin | No command polling |
| Measurement driver/tests | Samples OS/server resources and readiness with deadlines | Explicit instrumentation, excluded from claims about production idle behavior |
| Optional interactive sand demo | OS `poll`/`ppoll` uses a 50 ms timeout for cancellation and frame updates | Separate terminal rendering path; not a headless messaging wait |

The prototypes' consumers have one owner per inbox. The host joins its consumer
goroutines; callback errors return to the host, so it must not immediately retry
failed saves in an unbounded loop. Valkey uses a single shared client per process,
but blocked reads can require additional connections; the resource report measures
that cost rather than assuming sharing a client means sharing one socket.

During measured idle windows, administrative queries are kept outside the CPU
interval. Comparing server command counters before and after verifies whether
queue reads repeat. Periodic Valkey housekeeping and transport keepalive are
distinct from application message polling and are still included in CPU costs.

SDK messaging scheduling now uses run-completion and message-arrival signals,
preserves complete tool-result batches, and does not check agent status on a timer.
The [integrated resource gate](agent-messaging-plan/04-integrated-resource-gate.md)
measures those paths with actual adapters and histories. Future A2A transport belongs in an adapter;
it does not require replacing the SDK's run/channel ownership model.
