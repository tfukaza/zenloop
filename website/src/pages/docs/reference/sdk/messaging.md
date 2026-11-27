---
layout: ../../../../layouts/Docs.astro
title: "sdk/messaging API"
---

# sdk/messaging API


Import `github.com/tfukaza/zenloop/sdk/messaging`. This reference includes all exported declarations and their source comments.

[Source](https://github.com/tfukaza/zenloop/tree/main/sdk/messaging)

```go
package messaging // import "github.com/tfukaza/zenloop/sdk/messaging"

Package messaging defines optional, backend-neutral agent messaging.
Inspired by Kaleado's https://github.com/Kaleado/nqueue and
https://github.com/Kaleado/nchat; independently implemented in Go. Importing
this package starts no workers, opens no connections, and enables no session
behavior. The embedded backend is explicitly constructed by the host.

CONSTANTS

const MaxAgentIDBytes = 128
    MaxAgentIDBytes bounds caller-provided identity metadata independently of
    bodies.

const MaxChannelNameBytes = 128
    MaxChannelNameBytes bounds nonempty, valid UTF-8, case-sensitive channel
    names.


VARIABLES

var (
	// ErrUnsupported means the selected backend does not implement this operation.
	ErrUnsupported = errors.New("messaging operation unsupported")
	// ErrClosed means the broker has ended admission.
	ErrClosed = errors.New("messaging broker closed")
	// ErrUnregistered means an agent identity is absent or its handle is stale.
	ErrUnregistered = errors.New("agent is not registered")
	// ErrDuplicateAgent means the identity already has an active registration.
	ErrDuplicateAgent = errors.New("agent is already registered")
	// ErrUnknownQueue means the destination does not exist in this broker.
	ErrUnknownQueue = errors.New("unknown queue")
	// ErrBusy means the inbox already has an active consumer, including a waiter.
	ErrBusy = errors.New("inbox has an active consumer")
	// ErrFull means a registration or pending-message capacity would be exceeded.
	ErrFull = errors.New("messaging capacity exceeded")
	// ErrTooLarge means an individual message exceeds its body-byte limit.
	ErrTooLarge = errors.New("message body too large")
	// ErrBatchTooSmall means the next eligible message cannot fit the read budget.
	ErrBatchTooSmall = errors.New("read byte budget cannot fit next message")
	// ErrInvalidArgument means a required argument or limit is invalid.
	ErrInvalidArgument = errors.New("invalid messaging argument")
	// ErrDenied means an authorization policy rejected an operation.
	ErrDenied = errors.New("messaging operation denied")
	// ErrConflict means explicit channel options disagree with existing settings.
	ErrConflict = errors.New("channel options conflict")
	// ErrNoRecipients means a publication has no eligible current subscribers.
	ErrNoRecipients = errors.New("channel has no recipients")
	// ErrNotEmpty means ordinary deletion would discard pending deliveries.
	ErrNotEmpty = errors.New("channel has pending messages")
	// ErrQueueClosing means deletion currently fences channel work.
	ErrQueueClosing = errors.New("channel is closing")
)

FUNCTIONS

func DefaultAuthorize(ctx OperationContext) error
    DefaultAuthorize permits publication, own-inbox reads, and open channel
    access. Channel deletion requires the original owner's registration.
    The backend validates registrations before invoking this policy.


TYPES

type AfterPublishCallback func(PublishResultContext)
    AfterPublishCallback observes a completed publication phase and cannot veto
    it. It runs once after valid input and authorization, including preparation,
    validation, cancellation and commit failures. Invalid or unauthorized
    requests do not enter the phase. Cached IPC retries do not repeat callbacks;
    observers are not durable notifications and cannot survive a service crash.

type Agent interface {
	ID() string
	Inbox() QueueID
	// Notifications coalesces arrivals without consuming messages. One scheduler owns
	// this channel; check pending messages after subscribing and after each wake.
	// The channel closes when the registration or broker ends.
	Notifications() <-chan struct{}
	Publish(context.Context, QueueID, Outgoing) (Receipt, error)
	// Subscribe creates a missing named channel and joins it atomically. The first
	// subscriber owns it. Repeated subscriptions with compatible options are no-ops.
	Subscribe(context.Context, string, ChannelOptions) (QueueID, error)
	// Unsubscribe waits for this member's affected saves, then discards its unread
	// channel messages. Cancellation preserves membership and pending messages.
	Unsubscribe(context.Context, QueueID) error
	// Queues lists channels visible through authorization, including closing ones.
	Queues(context.Context) ([]QueueInfo, error)
	// DeleteQueue defaults to owner-only access. Private inboxes cannot be deleted.
	DeleteQueue(context.Context, QueueID, DeleteOptions) error
	Peek(context.Context, ReadOptions) ([]Message, error)
	// Consume reserves one batch, saves outside state locks, and consumes on nil.
	// Cancellation racing a successful save does not undo consumption. Without
	// Wait, an empty read returns zero; with Wait, it sleeps until eligible work.
	// Cancellation joins bounded reservation-abort cleanup, which can outlast the
	// caller's deadline up to the remote recovery budget. Unresolved aborts fence
	// the client; an uncertain successful-save commit still returns an error.
	// A closing channel stops the eligible FIFO prefix; reads cannot skip its
	// messages. Removal or reopening wakes waiting consumers.
	Consume(context.Context, ReadOptions, Handler) (int, error)
}
    Agent binds sender identity and access to its own inbox. Do not manufacture
    sender fields in Outgoing. Unregistration invalidates the handle
    permanently.

type AuthorizeCallback func(OperationContext) error
    AuthorizeCallback replaces default agent-access policy. Registration
    validity and handle ownership are checked independently and cannot be
    overridden.

type BeforePublishCallback func(PublishContext) error
    BeforePublishCallback validates the final candidate before commit.
    Its error rejects publication; changing the context snapshot cannot change
    the candidate.

type Broker interface {
	// ReserveIDs reserves 1 through wordid.BatchSize raw identities from this broker's authority.
	// Reserved identities are never reused, even when the caller discards them.
	ReserveIDs(context.Context, int) ([]string, error)
	Register(context.Context, string) (Agent, error)
	Unregister(context.Context, string) error
	// Queues lists named channels, including closing channels, without agent policy.
	Queues(context.Context) ([]QueueInfo, error)
	// DeleteQueue is trusted host administration; it bypasses agent authorization.
	DeleteQueue(context.Context, QueueID, DeleteOptions) error
	// Close permanently ends admission and cancels accepted operations. Its context
	// bounds waiting only; later calls can join cleanup after a wait times out.
	Close(context.Context) error
}
    Broker owns registrations and shared lifetime. Hosts may share it across
    sessions. Closing a session must not implicitly close a host-shared broker.

type Callbacks struct {
	Authorize      AuthorizeCallback
	PreparePublish PreparePublishCallback
	BeforePublish  BeforePublishCallback
	AfterPublish   AfterPublishCallback
	OnEvent        EventCallback
}
    Callbacks are optional and run outside broker locks. They may execute
    concurrently and must synchronize shared application state, honor
    cancellation, and not panic. Do not synchronously reenter broker/agent
    operations from a callback. Close joins accepted callbacks; an observer can
    delay an operation but cannot undo its commit.

type ChannelOptions struct {
	Urgency Urgency
	Echo    *bool
}
    ChannelOptions overrides creation defaults. Unspecified urgency and nil
    Echo accept an existing channel's settings; explicit conflicts return
    ErrConflict.

type Config struct {
	Tracing        *tracing.Provider
	Limits         Limits
	DefaultUrgency Urgency
	// DefaultChannelUrgency resolves Unspecified to Normal, unlike direct inboxes.
	DefaultChannelUrgency Urgency
	DefaultChannelEcho    bool
	Callbacks             Callbacks
}
    Config is snapshotted at construction. Callback closures remain
    application-owned. An unspecified DefaultUrgency selects Urgent. There are
    no live config setters.

func (c Config) Validate() error
    Validate checks the shared configuration contract without constructing a
    backend.

type DeleteOptions struct{ Discard bool }
    DeleteOptions permits explicit discard of unread messages. Deletion always
    waits for affected save callbacks; cancellation leaves the channel intact.

type Event struct {
	Kind        EventKind
	Operation   Operation
	AgentID     string
	RecipientID string
	Queue       QueueID
	MessageID   MessageID
	Count       int
	Bytes       int
	Err         error
}
    Event omits message bodies. Count and Bytes describe the observed
    batch/effect; Err preserves local callback/cancellation error identity
    through errors.Is. Remote handler failures reach the server as diagnostic
    text only.

type EventCallback func(EventContext)
    EventCallback observes committed effects and failures; it cannot veto them.

type EventContext struct {
	context.Context
	Event Event
}
    EventContext carries an operation context or the canceled backend shutdown
    context.

type EventKind string
    EventKind identifies a diagnostic observation, not an agent wakeup
    instruction.

const (
	Registered    EventKind = "registered"
	Unregistered  EventKind = "unregistered"
	Published     EventKind = "published"
	Inspected     EventKind = "inspected"
	Consumed      EventKind = "consumed"
	ConsumeFailed EventKind = "consume_failed"
	Rejected      EventKind = "rejected"
	Closed        EventKind = "closed"
	QueueCreated  EventKind = "queue_created"
	Subscribed    EventKind = "subscribed"
	Unsubscribed  EventKind = "unsubscribed"
	QueueClosing  EventKind = "queue_closing"
	QueueReopened EventKind = "queue_reopened"
	QueueDeleted  EventKind = "queue_deleted"
)
type Handler func(context.Context, []Message) error
    Handler saves one batch. Return nil only after saving succeeds. An error
    retains the batch; a panic propagates after reservation cleanup. External
    storage must save atomically or tolerate repeated delivery; no cross-store
    transaction exists.

type Limits struct {
	MaxAgents          int
	MaxChannels        int
	MaxPendingMessages int
	MaxPendingBytes    int
	MaxInboxMessages   int
	MaxInboxBytes      int
	MaxMessageBytes    int
}
    Limits requires positive bounds, including empty registrations. Pending
    bytes count bodies, including reserved batches, not allocator or snapshot
    overhead. MaxAgents, bounded identities, and message counts also bound
    queued metadata.

type Message struct {
	ID   MessageID
	From string
	// Queue is the original publication destination, including for channel copies.
	Queue   QueueID
	Body    string
	Urgency Urgency
}
    Message is an independently mutable projection. Its strings are immutable;
    replacing fields or slice entries does not modify queued originals.

type MessageID string
    MessageID identifies a publication generated by its broker.

type Operation string
    Operation identifies a host or agent action; only agent actions are
    authorized.

const (
	RegisterOperation    Operation = "register"
	UnregisterOperation  Operation = "unregister"
	PublishOperation     Operation = "publish"
	PeekOperation        Operation = "peek"
	ConsumeOperation     Operation = "consume"
	CreateOperation      Operation = "create"
	SubscribeOperation   Operation = "subscribe"
	UnsubscribeOperation Operation = "unsubscribe"
	QueuesOperation      Operation = "queues"
	DeleteQueueOperation Operation = "delete_queue"
)
type OperationContext struct {
	context.Context
	Operation   Operation
	AgentID     string
	RecipientID string
	Queue       QueueID
	// Channel is an owned snapshot, nil for direct inbox actions. IsOwner compares
	// registrations, rather than the reusable display name in Channel.OwnerID.
	Channel *QueueInfo
	IsOwner bool
}
    OperationContext contains owned identity snapshots, never management
    handles.

type Outgoing struct {
	Body    string
	Urgency Urgency
}
    Outgoing is caller-owned message content. Identity is bound by the agent
    handle.

type PreparePublishCallback func(PublishContext) (Outgoing, error)
    PreparePublishCallback replaces content before final validation and urgency
    resolution.

type PublishContext struct {
	OperationContext
	Outgoing Outgoing
}
    PublishContext adds the body/urgency candidate. A callback may replace
    Outgoing, but cannot change the bound actor or destination by changing
    context fields.

type PublishResultContext struct {
	PublishContext
	Receipt Receipt
	Err     error
}
    PublishResultContext observes an admitted publication after it finishes.
    Outgoing is the last prepared candidate (also on preparation error);
    Receipt is populated only after a successful commit. Err preserves local
    error identity, including custom callback errors. Remote callers receive
    only standard error identities.

type QueueID string
    QueueID identifies an inbox or channel in one broker, independently of its
    name.

type QueueInfo struct {
	ID          QueueID
	Name        string
	OwnerID     string
	Urgency     Urgency
	Echo        bool
	Subscribers int
	Closing     bool
}
    QueueInfo is an owned channel snapshot. Subscribers is a count, not
    identities. OwnerID names the original creator; reusing that name does not
    inherit ownership.

type ReadOptions struct {
	MaxMessages int
	MaxBytes    int
	Wait        bool
	UrgentOnly  bool
}
    ReadOptions bounds one read. MaxMessages and MaxBytes must be positive;
    bytes count bodies. Wait affects Consume only. UrgentOnly excludes normal
    messages.

type Receipt struct {
	MessageID MessageID
	Queue     QueueID
	// Recipients counts independent pending deliveries admitted atomically.
	Recipients int
}
    Receipt confirms publication admission, not recipient processing.

type Urgency uint8
    Urgency selects one of two independently ordered message lanes.

const (
	// Unspecified selects the configured default when publishing.
	Unspecified Urgency = iota
	// Urgent messages are read before normal messages.
	Urgent
	// Normal messages retain their FIFO order behind urgent messages.
	Normal
)
```
