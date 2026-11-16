package embedded

import (
	"context"

	"errors"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/wordid"
)

type channel struct {
	id            messaging.QueueID
	name, ownerID string
	owner         messaging.QueueID // Original registration, even after its agent departs.
	urgency       messaging.Urgency
	echo, closing bool
	fenceVersion  uint64 // Retains brief deletion fences for delayed unsubscribe waiters.
	members       map[*agent]struct{}
}

func (c *channel) info() messaging.QueueInfo {
	return messaging.QueueInfo{ID: c.id, Name: c.name, OwnerID: c.ownerID, Urgency: c.urgency, Echo: c.echo, Subscribers: len(c.members), Closing: c.closing}
}

func (a *agent) channelOperation(ctx context.Context, kind messaging.Operation, c *channel) messaging.OperationContext {
	info := c.info()
	return messaging.OperationContext{Context: ctx, Operation: kind, AgentID: a.id, Queue: c.id, Channel: &info, IsOwner: c.owner == a.queue}
}

// changedLocked creates a notification only when an operation needs to wait.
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

func (a *agent) wake() {
	select {
	case a.ready <- struct{}{}:
	default:
	}
	select {
	case a.notifications <- struct{}{}:
	default:
	}
}

func (c *channel) wake() {
	for a := range c.members {
		a.wake()
	}
}

func compatible(c *channel, opts messaging.ChannelOptions) bool {
	return (opts.Urgency == messaging.Unspecified || opts.Urgency == c.urgency) && (opts.Echo == nil || *opts.Echo == c.echo)
}

func (a *agent) Subscribe(ctx context.Context, name string, opts messaging.ChannelOptions) (messaging.QueueID, error) {
	b := a.broker
	ctx, finish, err := b.begin(ctx)
	if err != nil {
		return "", err
	}
	defer finish()
	op := messaging.OperationContext{Context: ctx, Operation: messaging.SubscribeOperation, AgentID: a.id}
	if name == "" || len(name) > messaging.MaxChannelNameBytes || !utf8.ValidString(name) || opts.Urgency > messaging.Normal {
		return "", b.reject(op, messaging.ErrInvalidArgument)
	}
	// Copy the optional value before any callback runs.
	if opts.Echo != nil {
		echo := *opts.Echo
		opts.Echo = &echo
	}
	for {
		b.mu.Lock()
		err = a.valid(ctx)
		existing := b.names[name]
		c := existing
		if err == nil && c != nil && c.closing {
			err = messaging.ErrQueueClosing
		}
		if err == nil && c != nil && !compatible(c, opts) {
			err = messaging.ErrConflict
		}
		if err == nil && c == nil && len(b.channels) >= b.cfg.Limits.MaxChannels {
			err = messaging.ErrFull
		}
		if err == nil && c == nil {
			urgency, echo := opts.Urgency, b.cfg.DefaultChannelEcho
			if urgency == messaging.Unspecified {
				urgency = b.cfg.DefaultChannelUrgency
			}
			if opts.Echo != nil {
				echo = *opts.Echo
			}
			id, allocationErr := wordid.Local().Next(ctx, "channel")
			err = allocationErr
			c = &channel{id: messaging.QueueID(id), name: strings.Clone(name), ownerID: a.id, owner: a.queue, urgency: urgency, echo: echo}
		}
		if c != nil {
			op = a.channelOperation(ctx, messaging.SubscribeOperation, c)
		}
		b.mu.Unlock()
		if err != nil {
			return "", b.reject(op, err)
		}
		if existing == nil {
			create := op
			create.Operation = messaging.CreateOperation
			if err = a.authorize(create); err != nil {
				return "", b.reject(create, err)
			}
			// Give each callback its own snapshot, including after a mutating callback.
			info := c.info()
			op.Channel = &info
		}
		if err = a.authorize(op); err != nil {
			return "", b.reject(op, err)
		}
		b.mu.Lock()
		err = a.valid(ctx)
		if err == nil && b.names[name] != existing {
			b.mu.Unlock()
			continue // Reauthorize the winner of a concurrent creation/deletion.
		}
		if err == nil && c.closing {
			err = messaging.ErrQueueClosing
		}
		if err == nil && existing == nil && len(b.channels) >= b.cfg.Limits.MaxChannels {
			err = messaging.ErrFull
		}
		if err != nil {
			b.mu.Unlock()
			return "", b.reject(op, err)
		}
		created := existing == nil
		if created {
			c.members = make(map[*agent]struct{})
			b.names[c.name], b.channels[c.id] = c, c
		}
		_, joined := c.members[a]
		if !joined {
			c.members[a] = struct{}{}
			if a.members == nil {
				a.members = make(map[messaging.QueueID]*channel)
			}
			a.members[c.id] = c
			b.notifyChanged()
		}
		b.mu.Unlock()
		if created {
			b.emit(ctx, event(op, messaging.QueueCreated))
		}
		if !joined {
			e := event(op, messaging.Subscribed)
			e.Count = 1
			b.emit(ctx, e)
		}
		return c.id, nil
	}
}

func (a *agent) Unsubscribe(ctx context.Context, id messaging.QueueID) error {
	b := a.broker
	ctx, finish, err := b.begin(ctx)
	if err != nil {
		return err
	}
	defer finish()
	op, c, err := b.channelAccess(ctx, a, messaging.UnsubscribeOperation, id)
	if err != nil {
		return b.reject(op, err)
	}
	if err = a.authorize(op); err != nil {
		return b.reject(op, err)
	}
	var waited bool
	var fenceVersion uint64
	for {
		b.mu.Lock()
		err = a.valid(ctx)
		if err == nil && waited && c.fenceVersion != fenceVersion {
			err = messaging.ErrQueueClosing
		}
		if err == nil && b.channels[id] != c {
			err = messaging.ErrUnknownQueue
		}
		if err == nil && c.closing {
			err = messaging.ErrQueueClosing
		}
		if err != nil {
			b.mu.Unlock()
			return b.reject(op, err)
		}
		if _, ok := c.members[a]; !ok {
			b.mu.Unlock()
			return nil
		}
		if !a.reserves(id) {
			count, bytes := a.dropQueue(id)
			delete(c.members, a)
			delete(a.members, id)
			a.wake()
			b.notifyChanged()
			b.mu.Unlock()
			e := event(op, messaging.Unsubscribed)
			e.Count = count
			e.Bytes = bytes
			b.emit(ctx, e)
			return nil
		}
		changed := b.changedLocked()
		waited, fenceVersion = true, c.fenceVersion
		b.mu.Unlock()
		select {
		case <-ctx.Done():
			return b.reject(op, b.check(ctx))
		case <-changed:
		}
	}
}

func (b *broker) validateChannel(ctx context.Context, a *agent, c *channel) error {
	if a != nil {
		if err := a.valid(ctx); err != nil {
			return err
		}
	} else if err := b.check(ctx); err != nil {
		return err
	}
	if b.channels[c.id] != c {
		return messaging.ErrUnknownQueue
	}
	return nil
}

// channelAccess snapshots under lock; authorization always runs after unlocking.
func (b *broker) channelAccess(ctx context.Context, a *agent, kind messaging.Operation, id messaging.QueueID) (messaging.OperationContext, *channel, error) {
	op := messaging.OperationContext{Context: ctx, Operation: kind, Queue: id}
	if a != nil {
		op.AgentID = a.id
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	err := b.check(ctx)
	if a != nil {
		err = a.valid(ctx)
	}
	c := b.channels[id]
	if err == nil && c == nil {
		if b.queues[id] != nil {
			err = messaging.ErrDenied
		} else {
			err = messaging.ErrUnknownQueue
		}
	}
	if c != nil {
		if a != nil {
			op = a.channelOperation(ctx, kind, c)
		} else {
			info := c.info()
			op.Channel = &info
		}
		if err == nil && c.closing {
			err = messaging.ErrQueueClosing
		}
	}
	return op, c, err
}

func (b *broker) Queues(ctx context.Context) ([]messaging.QueueInfo, error) {
	return b.listQueues(ctx, nil)
}
func (a *agent) Queues(ctx context.Context) ([]messaging.QueueInfo, error) {
	return a.broker.listQueues(ctx, a)
}

func (b *broker) listQueues(ctx context.Context, a *agent) ([]messaging.QueueInfo, error) {
	ctx, finish, err := b.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer finish()
	b.mu.Lock()
	err = b.check(ctx)
	if a != nil {
		err = a.valid(ctx)
	}
	ops := make([]messaging.OperationContext, 0, len(b.channels))
	if err == nil {
		for _, c := range b.channels {
			if a != nil {
				ops = append(ops, a.channelOperation(ctx, messaging.QueuesOperation, c))
			} else {
				info := c.info()
				ops = append(ops, messaging.OperationContext{Context: ctx, Operation: messaging.QueuesOperation, Queue: c.id, Channel: &info})
			}
		}
	}
	b.mu.Unlock()
	if err != nil {
		return nil, err
	}
	infos := make([]messaging.QueueInfo, 0, len(ops))
	for _, op := range ops {
		info := *op.Channel
		if a != nil {
			if err = a.authorize(op); errors.Is(err, messaging.ErrDenied) {
				continue
			} else if err != nil {
				return nil, b.reject(op, err)
			}
		}
		infos = append(infos, info)
	}
	b.mu.Lock()
	err = b.check(ctx)
	if a != nil {
		err = a.valid(ctx)
	}
	b.mu.Unlock()
	if err != nil {
		return nil, err
	}
	slices.SortFunc(infos, func(a, b messaging.QueueInfo) int { return strings.Compare(a.Name, b.Name) })
	return infos, nil
}

func (b *broker) DeleteQueue(ctx context.Context, id messaging.QueueID, opts messaging.DeleteOptions) error {
	return b.deleteQueue(ctx, nil, id, opts)
}
func (a *agent) DeleteQueue(ctx context.Context, id messaging.QueueID, opts messaging.DeleteOptions) error {
	return a.broker.deleteQueue(ctx, a, id, opts)
}

func (b *broker) deleteQueue(ctx context.Context, a *agent, id messaging.QueueID, opts messaging.DeleteOptions) error {
	ctx, finish, err := b.begin(ctx)
	if err != nil {
		return err
	}
	defer finish()
	op, c, err := b.channelAccess(ctx, a, messaging.DeleteQueueOperation, id)
	if err != nil {
		return b.reject(op, err)
	}
	if a != nil {
		if err = a.authorize(op); err != nil {
			return b.reject(op, err)
		}
	}
	b.mu.Lock()
	err = b.validateChannel(ctx, a, c)
	if err == nil && c.closing {
		err = messaging.ErrQueueClosing
	}
	if err != nil {
		b.mu.Unlock()
		return b.reject(op, err)
	}
	c.closing = true
	c.fenceVersion++
	c.wake()
	b.notifyChanged()
	b.mu.Unlock()
	// Any failure after taking the fence restores availability without dropping data.
	defer func() {
		b.mu.Lock()
		reopen := b.channels[id] == c && c.closing
		if reopen {
			c.closing = false
			c.wake()
			b.notifyChanged()
		}
		b.mu.Unlock()
		if reopen {
			b.emit(ctx, event(op, messaging.QueueReopened))
		}
	}()
	b.emit(ctx, event(op, messaging.QueueClosing))
	for {
		b.mu.Lock()
		err = b.validateChannel(ctx, a, c)
		reserved := false
		if err == nil {
			for member := range c.members {
				if member.reserves(id) {
					reserved = true
					break
				}
			}
		}
		if err != nil {
			b.mu.Unlock()
			return b.reject(op, err)
		}
		if reserved {
			changed := b.changedLocked()
			b.mu.Unlock()
			select {
			case <-ctx.Done():
				return b.reject(op, b.check(ctx))
			case <-changed:
			}
			continue
		}
		count, bytes := 0, 0
		for member := range c.members {
			for _, q := range member.lanes {
				for _, m := range q.pending() {
					if m.Queue == id {
						count++
						bytes += len(m.Body)
					}
				}
			}
		}
		if count > 0 && !opts.Discard {
			b.mu.Unlock()
			return b.reject(op, messaging.ErrNotEmpty)
		}
		for member := range c.members {
			member.dropQueue(id)
			delete(member.members, id)
			member.wake()
		}
		delete(b.channels, id)
		delete(b.names, c.name)
		c.members = nil
		b.notifyChanged()
		b.mu.Unlock()
		e := event(op, messaging.QueueDeleted)
		e.Count = count
		e.Bytes = bytes
		b.emit(ctx, e)
		return nil
	}
}
