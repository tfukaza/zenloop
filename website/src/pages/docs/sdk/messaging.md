---
layout: ../../../layouts/Docs.astro
title: "Messaging interfaces and delivery"
---

# Messaging interfaces and delivery


## Example

Connects a real-model session to an existing Garden broker, publishes a review instruction to its inbox, then asks the model to use that message. The service must use namespace demo. The function below accepts the caller’s context. Provider effort is configured beside the model ID, and the root definition is passed separately from session-wide configuration. Credentials default to `OPENAI_API_KEY`, read for each request. Set it before running; no keychain fallback is used.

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

	socket := os.Getenv("GARDEN_SOCKET")
	if socket == "" {
		return fmt.Errorf("set GARDEN_SOCKET to a running Garden service socket")
	}
	broker, err := remote.New(ctx, remote.Config{SocketPath: socket, Namespace: "demo"})
	if err != nil {
		return err
	}
	defer broker.Close(context.Background())
	root := &sdk.Agent{Clients: clients,
		Name: "assistant",
		Parameters: agentctx.AgentParameters{
			Model: m,
		},
	}
	session, err := sdk.NewSession(ctx, root, sdk.SessionConfig{
		Messaging: broker,
		Delivery: sdk.DeliveryConfig{
			DisableIdleWakeup: true,
		},
	})
	if err != nil {
		return err
	}
	defer session.Close(context.Background())

	sender, err := broker.Register(ctx, "docs-review-lead")
	if err != nil {
		return err
	}
	_, err = sender.Publish(ctx, session.Inbox(), messaging.Outgoing{Body: "The documentation deployment must include an internal-link check.", Urgency: messaging.Normal})
	if err != nil {
		return err
	}
	err = session.Start("Use the review-lead message in your inbox to propose a documentation deployment checklist.")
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
export GARDEN_SOCKET="/absolute/path/to/garden.sock"
go run ./examples/docs/garden
```

[Example source](https://github.com/tfukaza/zenloop/blob/main/examples/docs/garden/main.go)

```go
// Command garden demonstrates Zenloop with a real OpenAI model.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/messaging/remote"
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

	socket := os.Getenv("GARDEN_SOCKET")
	if socket == "" {
		return fmt.Errorf("set GARDEN_SOCKET to a running Garden service socket")
	}
	broker, err := remote.New(ctx, remote.Config{SocketPath: socket, Namespace: "demo"})
	if err != nil {
		return err
	}
	defer func() {
		cleanup, done := context.WithTimeout(context.Background(), 10*time.Second)
		defer done()
		if err := broker.Close(cleanup); err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
	}()
	root := &sdk.Agent{Clients: clients,
		Name: "assistant",
		Parameters: agentctx.AgentParameters{
			Model: m,
		},
	}
	session, err := sdk.NewSession(ctx, root, sdk.SessionConfig{
		Messaging: broker,
		Delivery: sdk.DeliveryConfig{
			DisableIdleWakeup: true,
		},
	})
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

	sender, err := broker.Register(ctx, "docs-review-lead")
	if err != nil {
		return err
	}
	_, err = sender.Publish(ctx, session.Inbox(), messaging.Outgoing{Body: "The documentation deployment must include an internal-link check.", Urgency: messaging.Normal})
	if err != nil {
		return err
	}
	err = session.Start("Use the review-lead message in your inbox to propose a documentation deployment checklist.")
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

Importing messaging opens no connections and starts no workers. Hosts explicitly construct an embedded or remote broker and attach it to SessionConfig. Broker lifetime can span sessions, so session shutdown does not close a host-shared broker. Receipts confirm publication admission, not recipient processing. Urgent and normal lanes preserve their own ordering. Consumption handlers must save atomically or tolerate repeat delivery.

## Detailed contract and examples

## Messaging contract

Messaging is optional and backend-neutral. Construct an embedded broker or a
remote Garden client explicitly, then pass it to `sdk.SessionConfig.Messaging`.
Each runtime agent has its own registration. A broker shared across sessions is
owned by the calling application. See [the SDK example](https://github.com/tfukaza/zenloop/blob/main/examples/messaging/main.go)
and [Garden service configuration](/docs/garden/architecture/). The
[two-session agent demo](https://github.com/tfukaza/zenloop/blob/main/examples/messaging-agent/README.md) adds real SDK
delivery and selected tools with deterministic models, without API credentials.

Direct inbox publication and channel publication return admission receipts;
receipts do not imply that the receiving agent has processed a message. Inspection
does not consume messages. Successful save callbacks commit a reserved batch;
failed callbacks retain it. In-memory history updates are not crash recovery.
See [agent lifetime and wake-up](/docs/sdk/lifecycle/) for session integration.

## SDK delivery and configuration

`SessionConfig.Delivery` is copied at construction and applies to every agent in
that session. The zero value preserves automatic delivery and idle wakeups.
`Delivery.Limits` independently bounds each broker batch: zero fields select
32 messages, 4 MiB of bodies and 4 MiB of rendered text. Negative values fail
construction. `QueueLimits` bounds local submitted operations only; changing it
does not change broker-delivery limits.

```go
cfg.Delivery = sdk.DeliveryConfig{
    DisableIdleWakeup: true,
    Limits: sdk.DeliveryLimits{
        MaxMessages: 8, MaxBytes: 32 << 10, MaxRenderedBytes: 40 << 10,
    },
}
cfg.Root.Callbacks.ShouldDeliver = sdk.DefaultShouldDeliver
cfg.Root.Callbacks.FormatDelivery = func(c sdk.DeliveryContext) (string, error) {
    return sdk.DefaultFormatDelivery(c)
}
// After constructing the session with cfg:
count, err := session.DeliverPending(ctx)
```

`Agent.DeliverPending` inserts one bounded batch into retained user-role history
without starting a model task. Zero means empty or intentionally deferred. It
rejects busy/editing/scheduling, failed, stopped, deleted and closed agents.
Disabling idle wakeups gives the host control over when idle messages are
inserted; active tasks still receive urgent messages after complete tool-result
batches and normal messages at task-start/completion boundaries. Explicit starts,
local submissions and background completions remain enabled.

`BeforeDelivery` validates a nonempty reserved batch. `AfterDelivery` observes
its outcome and saved-message count, including failure after history insertion.
Per-agent `AgentCallbacks.ShouldDeliver` accepts or defers the entire reserved
batch. `FormatDelivery` returns text, whose nonempty output must fit the rendered-byte limit. `ShouldWake`
can suppress idle task admission; explicit delivery bypasses it. Nil callbacks
use the exported `DefaultShouldDeliver`, `DefaultFormatDelivery` and
`DefaultShouldWake` behavior. Default formatting includes identity, sender,
destination and unchanged body bytes. A custom formatter controls its own text
and cannot edit queued originals, previous history or provider replay.

Each callback receives independent `DeliveryContext` snapshots with the agent,
messages, resolved limits, boundary reason and task ID when present. Callback
mutations do not alter subsequent callbacks or enforced limits. Callbacks run
outside state locks under the delivery reservation and may run concurrently
across agents. Honor cancellation, synchronize captured state, and do not
synchronously reenter or wait on the same agent or broker. No configuration
files are introduced. Delivery callbacks use the normal per-agent
`Session.Update` mechanism; limits and the static idle-wakeup flag remain
session construction-time settings.

Idle decisions occur before task admission: deferral creates no task or model
request. New arrivals, that agent's eligible task boundaries and explicit checks
can reconsider deferred input; application-state changes alone do not wake it.
Unrelated agents' wakeups do not repeatedly retry the batch. Reserved idle
delivery uses a short-lived owned worker so one agent's callback cannot block
another; no polling, retry timer or persistent idle delivery worker is added. `WaitIdle` may settle with deferred/suppressed messages pending.

Formatting errors, cancellation before insertion and transcript-write errors
retain the batch. History/log insertion precedes acknowledgment. The returned
count reports messages saved even if acknowledgment later errors; such uncertainty
fails the agent to prevent blind duplicate insertion. History and broker storage
have no cross-store exactly-once transaction. Later provider failure or compaction
does not requeue delivered messages, and shutdown still discards registrations.

`BeforeDelivery` can reject a reserved batch before policy/formatting.
`AfterDelivery` observes its final disposition and saved count, including failures,
before the agent reservation is released. Each uses an independent snapshot; the
observer cannot change the outcome.

Agent `OnEvent` observes `DeliveryCommitted`, `DeliveryDeferred`, `WakeSuppressed`
and idle `SchedulingFailed` diagnostics. `Event.Delivery` contains the boundary,
count and original body bytes, never bodies. Static disabled-wake notifications
have zero counts because they require no queue read. Broker observers can see
intentional policy deferral as an aborted save reservation; the SDK reports it
as deferral, not failure.

SDK `Agent.Publish`, `Subscribe`, `Unsubscribe`, `Queues`, `DeleteQueue` and
`PeekMessages` use its private registration and ordinary agent authorization.
They are joined by session/agent teardown. `PeekMessages` requires positive count
and body budgets no greater than delivery limits and never drains. Unbound agents
return `messaging.ErrUnsupported`; the consumer handle stays private.

## Optional model-facing tools

Import `sdk/messaging/tools` and select individual recipes in
`Agent.Tools`, for example `messagingtools.Publish{}` and
`messagingtools.PeekMessages{}`. Broker binding alone adds no tools.

| Recipe | Model tool | Capability |
| --- | --- | --- |
| `Publish` | `publish` | Admission to an inbox or channel, using the caller's identity |
| `Subscribe` | `subscribe` | Join/create a named channel |
| `Unsubscribe` | `unsubscribe` | Leave and discard this member's unread channel copies |
| `ListQueues` | `list_queues` | Discover visible named channels |
| `PeekMessages` | `peek_messages` | Bounded, nondraining own-inbox inspection |
| `DeleteQueue` | `delete_queue` | Agent-authorized deletion; unread data needs `discard: true` |

All tools execute in the foreground and bind independently to the actual runtime
agent, including when recipes are shared. Strict schemas accept no sender override,
foreign-inbox inspection or consuming operation. Inspection requires positive
`max_messages` and `max_bytes` within host delivery limits. Tool publication success
means admitted, not processed. Authorization, capacity and lifecycle errors remain
ordinary tool errors; uncertain remote outcomes must not be blindly republished.

Run `go run ./examples/messaging-agent` for the complete credential-free demo.

The [Phase 5 resource comparison](https://github.com/tfukaza/zenloop/blob/main/docs/messaging-phase5-resources.md) records idle RAM,
active peaks, latency and queue operations for frozen baseline/candidate builds.
Some active peaks increased. Memory measurements are informational; there is no fixed RAM cap.

## Broker API and defaults

- `Session.Subscribe(ctx, name, ChannelOptions) (QueueID, error)` creates a missing
  channel and joins it atomically. The first subscriber owns it. Compatible repeat
  subscriptions are no-ops; concurrent first subscriptions converge on one channel.
- `Agent.Unsubscribe(ctx, id) error` leaves and discards that member's unread
  channel deliveries. An absent membership is a no-op for an existing channel.
- `Agent.Queues(ctx)` and `Broker.Queues(ctx)` return channel snapshots with opaque
  ID, name, original owner name, resolved urgency/echo, subscriber count and closing
  status. Names are case-sensitive, nonempty valid UTF-8, limited to 128 bytes.
  Results are sorted by name. Private inboxes are excluded.
- `Session.DeleteQueue(ctx, id, DeleteOptions)` defaults to owner-only access.
  `Broker.DeleteQueue` is trusted host administration and bypasses agent policy.
  Neither operation can delete a private inbox.
- `Limits.MaxChannels` is required and positive, alongside the existing bounds.
  Memberships are bounded by `MaxAgents × MaxChannels`.
- `Config.DefaultChannelUrgency` defaults to `Normal` and
  `Config.DefaultChannelEcho` to false. Direct inboxes keep their separate default
  urgency (`Urgent` when unspecified). `ChannelOptions.Urgency` overrides creation
  urgency; `Echo *bool` can explicitly choose either value. Unspecified fields
  accept existing settings; explicit disagreements return `ErrConflict` without
  changing membership. Settings are immutable after creation.

Ownership belongs to the original registration, not its reusable display name.
Channels survive owner unregistration. A later agent registered under the same
name gains no ownership; the host can still administer the orphaned channel.
Recreating a deleted name generates a fresh ID; old IDs return `ErrUnknownQueue`.

## Publication and reads

A publisher need not subscribe. Recipients are the subscribers present at commit,
after publication hooks finish. Echo disabled excludes the sender. A publication
with no eligible recipients returns `ErrNoRecipients` and an empty receipt; it
retains no history for later subscribers.

Publication validates every recipient's inbox and global capacity before any
mutation. Admission is all-or-none. One immutable body and message ID are shared
across independent recipient deliveries; count/body-byte quotas charge every
recipient, including reserved saves. `Receipt.Recipients` records the fanout
(direct inbox publication reports one). `PreparePublish` transforms content; `BeforePublish` validates the resolved
candidate; `AfterPublish` observes the receipt/error. See [callback contracts](/docs/sdk/callbacks/).

Each agent reads its direct and channel deliveries through the same urgent/normal
FIFO lanes. `Message.Queue` identifies the original destination, not the reader's
inbox. Late subscribers receive future publications only; one member's consumption
never drains another's copy. Snapshots and handler projections remain independently
mutable without changing broker-owned state.

Consumption returns after reservation cleanup, including when canceled. Remote
abort cleanup uses the client's bounded recovery budget and may outlast the
caller's deadline; SDK task/session wait contexts still bound waiting separately.
If abort cannot be established, the remote client closes rather than leave a
healthy handle with unknown reservation state. Session/agent teardown joins this
cleanup before unregistering. Consume commit/abort does not emit a message-arrival
notification; actual publications and channel lifecycle changes still do.

## Leaving and deletion while saves are active

Unsubscribe waits only for that member's active save batch containing the channel.
It does not close the channel or block unrelated saves/empty waiting consumers.
Successful removal atomically drops membership and unread channel deliveries;
cancellation preserves both. If deletion starts while unsubscribe waits, it
returns `ErrQueueClosing` without removing membership.

Deletion authorizes first, then marks the channel closing and waits for affected
save callbacks. It never cancels those saves. While closing:

- Publish, subscribe, unsubscribe and competing delete calls return `ErrQueueClosing`.
- Inspection remains available, including closing metadata.
- New consumption stops its eligible FIFO prefix at the first closing-channel
  message. It cannot skip that head for another message or a lower-priority lane.
  Nonwaiting reads can return zero; waiting reads sleep until removal/reopening,
  other eligible work or cancellation.

Once saves finish, ordinary deletion returns `ErrNotEmpty` if unread copies remain.
`DeleteOptions{Discard: true}` explicitly permits dropping them. Successful deletion
removes the channel, memberships and remaining copies atomically, preserving
unrelated messages and reserved prefixes. Failed/canceled deletion reopens the
channel and wakes waiters without discarding data. Concurrent successful saves
still commit normally. Unregister retains its existing `ErrBusy` behavior for an
active consumer, and otherwise removes memberships and that agent's pending data.

Waits use context cancellation and notifications, without polling, timers, or idle
workers. Shutdown cancels admitted removal waits and joins active callbacks before
releasing storage.

## Hooks and access

`OperationContext.Channel` is an owned metadata snapshot; `IsOwner` compares the
original registration. Creation and subscription receive separate authorization
calls, so rejecting either leaves no partial channel. Default access permits
registered agents to discover, subscribe and publish, and only owners to delete.
Custom `Authorize` replaces this policy while registration/handle validity remains
mandatory. State is revalidated after hooks and waits.

Agent discovery checks policy per channel: `ErrDenied` hides it; other policy
errors fail the call. Host discovery/deletion bypass agent authorization. Discovery
is a snapshot and can become stale during callbacks or concurrent operations.
Lifecycle diagnostics add `QueueCreated`, `Subscribed`, `Unsubscribed`,
`QueueClosing`, `QueueReopened`, and `QueueDeleted`; `Published` counts logical
recipient deliveries/bytes. Hooks run outside locks, may execute concurrently,
and must honor the existing no-synchronous-reentry contract. Events omit bodies.

Run `go run ./examples/messaging` for direct publication, inspection, failed and
successful saves, broadcasts, membership, and owner deletion. The
[historical implementation plan and allocation measurements](https://github.com/tfukaza/zenloop/blob/main/docs/archive/agent-messaging-plan/02-channels-ownership.md)
remain available separately.


## API reference

[Exported types, fields, functions, and methods](/docs/reference/sdk/messaging/).


## Continue reading

- [Your first SDK agent](/docs/sdk/first-agent/)
- [Define and add tools](/docs/sdk/tool-assistant/)
- [Build a team of agents](/docs/sdk/agent-team/)
- [Sessions, agents, definitions, and tasks](/docs/sdk/runtime/)
- [Lifecycle, scheduling, and cancellation](/docs/sdk/lifecycle/)
- [Models and provider adapters](/docs/sdk/models/)
- [Messages, history, and transcripts](/docs/sdk/history/)
- [Tools and execution](/docs/sdk/tools/)
- [Tool authoring and generation](/docs/sdk/tool-generation/)
- [Skills](/docs/sdk/skills/)
- [Subagents and retained work](/docs/sdk/subagents/)
- [Background work](/docs/sdk/background/)
- [Callbacks and events](/docs/sdk/callbacks/)
- [Runtime configuration and capability policy](/docs/sdk/configuration/)
- [Context management and compaction](/docs/sdk/context/)
- [Structured results](/docs/sdk/results/)
- [Workspaces, identities, and credentials](/docs/sdk/resources/)
- [SDK package and API index](/docs/sdk/api/)

