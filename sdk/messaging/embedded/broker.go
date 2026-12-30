// Package embedded implements bounded, event-driven, in-process messaging.
// It imports no network client and enables no SDK session behavior implicitly.
package embedded

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/tracing"
	"github.com/tfukaza/zenloop/sdk/wordid"
)

type broker struct {
	mu           sync.Mutex
	ctx          context.Context
	cancel       context.CancelFunc
	cfg          messaging.Config
	agents       map[string]*agent
	inboxes      map[messaging.QueueID]*agent
	channels     map[messaging.QueueID]*channel
	names        map[string]*channel
	changed      chan struct{}
	count, bytes int
	active       int
	idle         chan struct{}
	done         chan struct{}
}

// New constructs an explicitly enabled broker. Configuration is copied; callback
// captures remain shared. No goroutine runs while idle. Backend cancellation
// starts cleanup and permanently ends admission; Close joins that cleanup.
func New(backendCtx context.Context, cfg messaging.Config) (messaging.Broker, error) {
	if backendCtx == nil {
		return nil, fmt.Errorf("%w: backend context is required", messaging.ErrInvalidArgument)
	}
	if err := backendCtx.Err(); err != nil {
		return nil, err
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if cfg.DefaultUrgency == messaging.Unspecified {
		cfg.DefaultUrgency = messaging.Urgent
	}
	if cfg.DefaultChannelUrgency == messaging.Unspecified {
		cfg.DefaultChannelUrgency = messaging.Normal
	}
	ctx, cancel := context.WithCancel(backendCtx)
	b := &broker{ctx: ctx, cancel: cancel, cfg: cfg, agents: make(map[string]*agent), inboxes: make(map[messaging.QueueID]*agent),
		channels: make(map[messaging.QueueID]*channel), names: make(map[string]*channel), done: make(chan struct{})}
	context.AfterFunc(ctx, b.shutdown)
	return b, nil
}

func (b *broker) check(ctx context.Context) error {
	if b.ctx.Err() != nil {
		return messaging.ErrClosed
	}
	return ctx.Err()
}

// begin reserves operation lifetime before callbacks can run. Shutdown creates
// its wait channel under the same lock, so it cannot miss an admitted operation.
func (b *broker) begin(ctx context.Context) (context.Context, func(), error) {
	if ctx == nil {
		return nil, nil, fmt.Errorf("%w: context is required", messaging.ErrInvalidArgument)
	}
	b.mu.Lock()
	if err := b.check(ctx); err != nil {
		b.mu.Unlock()
		return nil, nil, err
	}
	b.active++
	b.mu.Unlock()
	opCtx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(b.ctx, cancel)
	return opCtx, func() {
		stop()
		cancel()
		b.mu.Lock()
		b.active--
		if b.active == 0 && b.idle != nil {
			close(b.idle)
		}
		b.mu.Unlock()
	}, nil
}

func (b *broker) changedLocked() <-chan struct{} {
	if b.changed == nil {
		b.changed = make(chan struct{})
	}
	return b.changed
}

func (b *broker) notifyChanged() {
	if b.changed != nil {
		close(b.changed)
		b.changed = nil
	}
}

var traceEventKinds = map[messaging.EventKind]string{
	messaging.Registered:      tracing.EventMessagingRegistered,
	messaging.Unregistered:    tracing.EventMessagingUnregistered,
	messaging.Published:       tracing.EventMessagingPublished,
	messaging.Inspected:       tracing.EventMessagingInspected,
	messaging.Consumed:        tracing.EventMessagingConsumed,
	messaging.ConsumeFailed:   tracing.EventMessagingConsumeFailed,
	messaging.Rejected:        tracing.EventMessagingRejected,
	messaging.Closed:          tracing.EventMessagingClosed,
	messaging.ChannelCreated:  tracing.EventMessagingChannelCreated,
	messaging.Subscribed:      tracing.EventMessagingSubscribed,
	messaging.Unsubscribed:    tracing.EventMessagingUnsubscribed,
	messaging.ChannelClosing:  tracing.EventMessagingChannelClosing,
	messaging.ChannelReopened: tracing.EventMessagingChannelReopened,
	messaging.ChannelDeleted:  tracing.EventMessagingChannelDeleted,
}

func (b *broker) emit(ctx context.Context, e messaging.Event) {
	b.cfg.Tracing.Emit(ctx, tracing.Event{Kind: traceEventKinds[e.Kind], Attributes: map[string]string{"operation": string(e.Operation), "agent_id": e.AgentID, "recipient_id": e.RecipientID, "queue": string(e.Queue)}, Measurements: map[string]float64{"count": float64(e.Count), "bytes": float64(e.Bytes)}})
	if fn := b.cfg.Callbacks.OnEvent; fn != nil {
		fn(messaging.EventContext{Context: ctx, Event: e})
	}
}

func event(op messaging.OperationContext, kind messaging.EventKind) messaging.Event {
	return messaging.Event{Kind: kind, Operation: op.Operation, AgentID: op.AgentID, RecipientID: op.RecipientID, Queue: op.Queue}
}

func (b *broker) reject(op messaging.OperationContext, err error) error {
	err = fmt.Errorf("%s: %w", op.Operation, err)
	e := event(op, messaging.Rejected)
	e.Err = err
	b.emit(op.Context, e)
	return err
}

func (b *broker) Register(ctx context.Context, id string) (messaging.Agent, error) {
	ctx, finish, err := b.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer finish()
	op := messaging.OperationContext{Context: ctx, Operation: messaging.RegisterOperation, AgentID: id}
	if id == "" || len(id) > messaging.MaxAgentIDBytes {
		return nil, b.reject(op, messaging.ErrInvalidArgument)
	}
	b.mu.Lock()
	err = b.check(ctx)
	if err == nil && b.agents[id] != nil {
		err = messaging.ErrDuplicateAgent
	}
	if err == nil && len(b.agents) >= b.cfg.Limits.MaxAgents {
		err = messaging.ErrFull
	}
	if err != nil {
		b.mu.Unlock()
		return nil, b.reject(op, err)
	}
	ids, allocationErr := wordid.ReserveLocal(ctx, 1)
	if allocationErr != nil {
		b.mu.Unlock()
		return nil, b.reject(op, allocationErr)
	}
	a := &agent{broker: b, id: strings.Clone(id), queue: messaging.QueueID(wordid.Prefix("inbox", ids[0])), ready: make(chan struct{}, 1), notifications: make(chan struct{}, 1)}
	b.agents[a.id] = a
	b.inboxes[a.queue] = a
	b.mu.Unlock()
	op.AgentID = a.id
	op.RecipientID = a.id
	op.Queue = a.queue
	e := event(op, messaging.Registered)
	e.Count = 1
	b.emit(ctx, e)
	return a, nil
}

func (b *broker) Unregister(ctx context.Context, id string) error {
	ctx, finish, err := b.begin(ctx)
	if err != nil {
		return err
	}
	defer finish()
	op := messaging.OperationContext{Context: ctx, Operation: messaging.UnregisterOperation, AgentID: id}
	b.mu.Lock()
	a := b.agents[id]
	err = b.check(ctx)
	if err == nil && a == nil {
		err = messaging.ErrUnregistered
	}
	if err == nil && a.busy {
		err = messaging.ErrBusy
	}
	if err != nil {
		b.mu.Unlock()
		return b.reject(op, err)
	}
	op.AgentID = a.id
	op.RecipientID = a.id
	op.Queue = a.queue
	e := event(op, messaging.Unregistered)
	e.Count = a.count
	e.Bytes = a.bytes
	b.count -= a.count
	b.bytes -= a.bytes
	for _, c := range a.members {
		delete(c.members, a)
	}
	a.clear()
	delete(b.agents, a.id)
	delete(b.inboxes, a.queue)
	b.notifyChanged()
	b.mu.Unlock()
	b.emit(ctx, e)
	return nil
}

func (b *broker) shutdown() {
	b.mu.Lock()
	if b.active > 0 {
		b.idle = make(chan struct{})
	}
	idle := b.idle
	b.mu.Unlock()
	if idle != nil {
		<-idle
	}
	b.mu.Lock()
	e := messaging.Event{Kind: messaging.Closed, Count: b.count, Bytes: b.bytes}
	for _, a := range b.agents {
		a.clear()
	}
	b.agents = nil
	b.inboxes = nil
	b.channels = nil
	b.names = nil
	b.count = 0
	b.bytes = 0
	b.mu.Unlock()
	defer close(b.done)
	b.emit(b.ctx, e)
}

func (b *broker) Close(waitCtx context.Context) error {
	if waitCtx == nil {
		return fmt.Errorf("%w: wait context is required", messaging.ErrInvalidArgument)
	}
	b.cancel()
	select {
	case <-b.done:
		return nil
	default:
	}
	select {
	case <-b.done:
		return nil
	case <-waitCtx.Done():
		return waitCtx.Err()
	}
}

// ReserveIDs reserves identities from the process-wide local authority.
func (b *broker) ReserveIDs(ctx context.Context, count int) ([]string, error) {
	if ctx == nil || count < 1 || count > wordid.BatchSize {
		return nil, messaging.ErrInvalidArgument
	}
	ctx, finish, err := b.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer finish()
	return wordid.ReserveLocal(ctx, count)
}
