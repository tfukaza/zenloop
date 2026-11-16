package messaging

import "context"

// Operation identifies a host or agent action; only agent actions are authorized.
type Operation string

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

// OperationContext contains owned identity snapshots, never management handles.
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

// PublishContext adds the body/urgency candidate. A callback may replace Outgoing,
// but cannot change the bound actor or destination by changing context fields.
type PublishContext struct {
	OperationContext
	Outgoing Outgoing
}

// PublishResultContext observes an admitted publication after it finishes. Outgoing
// is the last prepared candidate (also on preparation error); Receipt is populated
// only after a successful commit. Err preserves local error identity, including
// custom callback errors. Remote callers receive only standard error identities.
type PublishResultContext struct {
	PublishContext
	Receipt Receipt
	Err     error
}

// EventKind identifies a diagnostic observation, not an agent wakeup instruction.
type EventKind string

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

// Event omits message bodies. Count and Bytes describe the observed batch/effect;
// Err preserves local callback/cancellation error identity through errors.Is.
// Remote handler failures reach the server as diagnostic text only.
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

// EventContext carries an operation context or the canceled backend shutdown context.
type EventContext struct {
	context.Context
	Event Event
}

// AuthorizeCallback replaces default agent-access policy. Registration validity
// and handle ownership are checked independently and cannot be overridden.
type AuthorizeCallback func(OperationContext) error

// PreparePublishCallback replaces content before final validation and urgency resolution.
type PreparePublishCallback func(PublishContext) (Outgoing, error)

// BeforePublishCallback validates the final candidate before commit. Its error
// rejects publication; changing the context snapshot cannot change the candidate.
type BeforePublishCallback func(PublishContext) error

// AfterPublishCallback observes a completed publication phase and cannot veto it.
// It runs once after valid input and authorization, including preparation,
// validation, cancellation and commit failures. Invalid or unauthorized requests
// do not enter the phase. Cached IPC retries do not repeat callbacks; observers
// are not durable notifications and cannot survive a service crash.
type AfterPublishCallback func(PublishResultContext)

// EventCallback observes committed effects and failures; it cannot veto them.
type EventCallback func(EventContext)

// Callbacks are optional and run outside broker locks. They may execute concurrently
// and must synchronize shared application state, honor cancellation, and not panic.
// Do not synchronously reenter broker/agent operations from a callback. Close joins
// accepted callbacks; an observer can delay an operation but cannot undo its commit.
type Callbacks struct {
	Authorize      AuthorizeCallback
	PreparePublish PreparePublishCallback
	BeforePublish  BeforePublishCallback
	AfterPublish   AfterPublishCallback
	OnEvent        EventCallback
}

// DefaultAuthorize permits publication, own-inbox reads, and open channel access.
// Channel deletion requires the original owner's registration.
// The backend validates registrations before invoking this policy.
func DefaultAuthorize(ctx OperationContext) error {
	if ctx.Context == nil {
		return ErrInvalidArgument
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if ctx.AgentID == "" || ctx.Queue == "" {
		return ErrDenied
	}
	if ctx.Channel != nil {
		switch ctx.Operation {
		case CreateOperation, SubscribeOperation, UnsubscribeOperation, QueuesOperation, PublishOperation:
			return nil
		case DeleteQueueOperation:
			if ctx.IsOwner {
				return nil
			}
		}
		return ErrDenied
	}
	switch ctx.Operation {
	case PublishOperation:
		if ctx.RecipientID != "" {
			return nil
		}
	case PeekOperation, ConsumeOperation:
		if ctx.AgentID == ctx.RecipientID {
			return nil
		}
	}
	return ErrDenied
}
