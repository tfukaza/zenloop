# Phase 1A: Backend evaluation; Phase 1B: Broker and inboxes

> Historical report: the fixed 32 MB RAM target and acceptance gate are retired. Zenloop has no process RAM cap.

Status: Phase 1A and Phase 1B implemented. [Phase 2 channels](02-channels-ownership.md)
are also implemented. Subsequent phases require their own design review. See the
[hybrid plan overview](../../plans/agent-messaging-plan.md).

## Phase 1A outcome

The separate [experimental module](../../../experiments/messaging/README.md) compares
a small embedded queue with Valkey Streams. It adds no production SDK dependency,
connection, broker process, or messaging configuration. Both prototypes implement
`Publish`, non-draining `Peek`, and callback-based `Consume` through the same
measurement interface. A runnable Go demo covers success, failed saves, inspection,
and idle cancellation. Names such as `Subscribe` and `Unsubscribe` belong to
channel membership in phase 2.

The [resource report](../messaging-backend-evaluation.md) informed selection of
embedded local queues and a future small client to shared ZenGarden/Valkey for IPC.
Account for clients and shared services together. Enabling messaging is an explicit
host decision; importing a client can have cost even when disabled.

Measurements cover SDK-only and client-linked-disabled baselines; embedded,
default-buffer Valkey, and tuned Valkey; 1/8/32 agents in one process; and genuine
communication between 2/8 processes. Workloads include idle receivers, bounded
backlogs, paced traffic, and short bursts at 1 KiB and 16 KiB, repeated three times.
Native results do not establish container resource costs.

## Phase 1B: implemented API

The [common API](../../../sdk/messaging/messaging.go) contains `messaging.Broker` and
`messaging.Agent` interfaces, queue/message identities, content, receipts, read
options, configuration, callbacks and portable errors.
`embedded.New(backendCtx, config)` returns that broker interface. The in-process
host is trusted; authentication and network transport are not part of this phase.

```go
lead, err := broker.Register(ctx, "lead")
if err != nil { return err }
reviewer, err := broker.Register(ctx, "reviewer")
if err != nil { return err }

_, err = lead.Publish(ctx, reviewer.Inbox(), messaging.Outgoing{
    Body: "Review the queue implementation.",
})
if err != nil { return err }

_, err = reviewer.Consume(ctx, messaging.ReadOptions{
    MaxMessages: 8, MaxBytes: 32 << 10, Wait: true,
}, saveMessages)
return err
```

The complete [standalone example](../../../sdk/examples/messaging/main.go) constructs
the broker, sets explicit limits, demonstrates retained messages after a failed
save, and joins shutdown. Task `go run ./sdk/examples/messaging` at the repository root.

- Host-owned registration gives each agent an inbox and binds sender identity.
  Duplicate active identities fail; stale handles cannot impersonate a replacement.
- `Publish` returns a receipt for admission; `Peek` inspects without consuming;
  `Consume` reserves one batch and invokes a handler. Nil consumes; failure or
  panic retains the original batch. Handler panic propagates after cleanup.
  Keep reservation bookkeeping private, without a processing acknowledgment API.
- Consumption means saved to the destination, not successfully processed by an
  LLM. Future SDK delivery commits only after history/transcript insertion succeeds.
  External-backend reconnect/uncertain-ack behavior needs a precise contract before
  production implementation; do not promise exactly-once external saves.
- Require positive agent-count, global/inbox pending-count/body-byte, and individual
  body-byte limits. Identities are bounded to 128 bytes. Reserved messages count
  toward capacity; lazy storage does not preallocate configured maximums.
- Read options require positive message-count/body-byte budgets. Never skip a
  message to fit a later one; an unfit head returns `ErrBatchTooSmall`. `Wait: false`
  makes one immediate check; `Wait: true` sleeps for eligible work. Peek ignores
  Wait. `UrgentOnly` excludes normal messages.
- Urgent and normal lanes are FIFO, with urgent first. Unspecified outgoing urgency
  selects the configured default, which defaults to urgent. Consumption removes
  its original reserved lanes even if new urgent work arrived during saving.
- `Authorize` replaces default policy, `BeforePublish` transforms body/urgency,
  and `OnEvent` observes committed effects and failures without receiving bodies.
  Exported `DefaultAuthorize` supports composition. Hooks run outside state locks
  with cancellation; do not synchronously reenter broker/agent operations.
- Configuration is snapshotted; callback closure state remains application-owned.
  Revalidate identity and capacity after callbacks. Policy cannot manufacture a
  sender or revive stale handles.
- Use event-driven notifications or blocking reads, cancellation, bounded workers,
  and explicit backend selection at startup. No process-count polling or automatic
  live queue migration.
- One active consumer per inbox includes waiting and handler execution. Unregister
  returns `ErrBusy` rather than discarding an active consumer's data. The broker
  itself has no steady-state worker; the host owns its consumer goroutines.
- Backend cancellation ends admission and cancels accepted contexts. Shutdown joins
  handlers and observers before clearing queues, and emits Closed once. Close's
  context bounds waiting only; later calls can join after a wait times out.
- Kaleado nqueue/nchat attribution is preserved in spec and SDK package documentation.

## Validation and allocation measurements

External-package tests cover registration, ordering and count/byte prefixes,
independent quotas, mutation/error/panic retention, successful saves racing
cancellation, priority arrivals during reservation, urgent-only waiting, stale
handles, identity replacement during callbacks, joined shutdown, policy sequencing,
and concurrent publishers. Independent reviews follow the shared workflow.

Go 1.27.3 / Apple M4, three warmed 100-operation samples:

| Publish + consume body | Bytes allocated per cycle | Allocations per cycle |
| --- | ---: | ---: |
| 1 KiB | 2,512 | 23 |
| 16 KiB | 17,872 | 23 |

These include generated message identity, ownership copies, cancellation and
operation lifetime tracking; payload construction is outside the timed loop.
Constructing/registering/closing 32 empty inboxes allocated about 28.3 KiB per cycle.
Allocation traffic is not retained heap or process RSS. No process-wide runtime
tuning, network client, pools or background polling are used.

```sh
go test -race ./sdk/messaging/...
go vet ./sdk/messaging/...
go test ./sdk/messaging/embedded -run '^$' -bench . -benchmem -benchtime=100x -count=3
```

## Completion and later phases

Phases 1A and 1B introduced the standalone broker. Phase 2 now extends it with
channels; its contract and newer allocation measurements live in the
[channel document](02-channels-ownership.md). ZenGarden transport, integrated
resource acceptance, messaging tools, and A2A remain separate work. Importing
messaging does not change SDK sessions or add a Valkey dependency. The 32 MB target
is not proven by queue-only allocations.

The later declarative-team workflow also remains separate: the root writes agent
definitions with queue names, explicitly loads them through the shared startup
loader, then requests batch spawning. Prepare all children and create/join their
queues before starting any child. New definitions apply to future instances only.

The executable contract tests and benchmark design received independent review;
implementation received a separate review. Repeat relevant checks when making
material changes, as specified in the overview's validation workflow.
