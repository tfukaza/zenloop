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

func (c *channel) info() messaging.ChannelInfo {
	return messaging.ChannelInfo{ID: c.id, Name: c.name, OwnerID: c.ownerID, Urgency: c.urgency, Echo: c.echo, Subscribers: len(c.members), Closing: c.closing}
}

func (a *agent) channelOperation(ctx context.Context, kind messaging.Operation, c *channel) messaging.OperationContext {
	info := c.info()
	return messaging.OperationContext{Context: ctx, Operation: kind, AgentID: a.id, Queue: c.id, Channel: &info, IsOwner: c.owner == a.queue}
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
	return a.joinChannel(ctx, name, opts, messaging.SubscribeOperation)
}

func (a *agent) CreateChannel(ctx context.Context, name string, opts messaging.ChannelOptions) (messaging.QueueID, error) {
	return a.joinChannel(ctx, name, opts, messaging.CreateChannelOperation)
}

func (a *agent) joinChannel(ctx context.Context, name string, opts messaging.ChannelOptions, kind messaging.Operation) (messaging.QueueID, error) {
	b := a.broker
	ctx, finish, err := b.begin(ctx)
	if err != nil {
		return "", err
	}
	defer finish()
	create := kind == messaging.CreateChannelOperation
	if name == "" || len(name) > messaging.MaxChannelNameBytes || !utf8.ValidString(name) || opts.Urgency > messaging.Normal {
		return "", b.reject(messaging.OperationContext{Context: ctx, Operation: kind, AgentID: a.id}, messaging.ErrInvalidArgument)
	}
	// Copy the optional value before any callback runs.
	if opts.Echo != nil {
		echo := *opts.Echo
		opts.Echo = &echo
	}
	for {
		op := messaging.OperationContext{Context: ctx, Operation: kind, AgentID: a.id}
		b.mu.Lock()
		err = a.valid(ctx)
		existing := b.names[name]
		c := existing
		if err == nil {
			switch {
			case create && c != nil:
				err = messaging.ErrConflict
			case create && len(b.channels) >= b.cfg.Limits.MaxChannels:
				err = messaging.ErrFull
			case !create && c == nil:
				err = messaging.ErrUnknownChannel
			case !create && c.closing:
				err = messaging.ErrChannelClosing
			case !create && !compatible(c, opts):
				err = messaging.ErrConflict
			}
		}
		if err == nil && create {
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
		var subscribeOp messaging.OperationContext
		if c != nil {
			subscribeOp = a.channelOperation(ctx, messaging.SubscribeOperation, c)
			op = subscribeOp
			if create {
				op = a.channelOperation(ctx, kind, c)
			}
		}
		b.mu.Unlock()
		if err != nil {
			return "", b.reject(op, err)
		}
		if create {
			if err = a.authorize(op); err != nil {
				return "", b.reject(op, err)
			}
		}
		if err = a.authorize(subscribeOp); err != nil {
			return "", b.reject(op, err)
		}
		b.mu.Lock()
		err = a.valid(ctx)
		if err == nil && b.names[name] != existing {
			if create {
				err = messaging.ErrConflict
			} else {
				b.mu.Unlock()
				continue // Reauthorize a replacement channel by name.
			}
		}
		if err == nil && c.closing {
			err = messaging.ErrChannelClosing
		}
		if err == nil && create && len(b.channels) >= b.cfg.Limits.MaxChannels {
			err = messaging.ErrFull
		}
		if err != nil {
			b.mu.Unlock()
			return "", b.reject(op, err)
		}
		if create {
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
		if create {
			b.emit(ctx, event(op, messaging.ChannelCreated))
		}
		if !joined {
			e := event(subscribeOp, messaging.Subscribed)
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
			err = messaging.ErrChannelClosing
		}
		if err == nil && b.channels[id] != c {
			err = messaging.ErrUnknownChannel
		}
		if err == nil && c.closing {
			err = messaging.ErrChannelClosing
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
		return messaging.ErrUnknownChannel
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
		if b.inboxes[id] != nil {
			err = messaging.ErrDenied
		} else {
			err = messaging.ErrUnknownChannel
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
			err = messaging.ErrChannelClosing
		}
	}
	return op, c, err
}

func (b *broker) Channels(ctx context.Context) ([]messaging.ChannelInfo, error) {
	return b.listChannels(ctx, nil)
}
func (a *agent) Channels(ctx context.Context) ([]messaging.ChannelInfo, error) {
	return a.broker.listChannels(ctx, a)
}

func (b *broker) listChannels(ctx context.Context, a *agent) ([]messaging.ChannelInfo, error) {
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
				ops = append(ops, a.channelOperation(ctx, messaging.ListChannelsOperation, c))
			} else {
				info := c.info()
				ops = append(ops, messaging.OperationContext{Context: ctx, Operation: messaging.ListChannelsOperation, Queue: c.id, Channel: &info})
			}
		}
	}
	b.mu.Unlock()
	if err != nil {
		return nil, err
	}
	infos := make([]messaging.ChannelInfo, 0, len(ops))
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
	slices.SortFunc(infos, func(a, b messaging.ChannelInfo) int { return strings.Compare(a.Name, b.Name) })
	return infos, nil
}

func (b *broker) DeleteChannel(ctx context.Context, id messaging.QueueID, opts messaging.DeleteChannelOptions) error {
	return b.deleteChannel(ctx, nil, id, opts)
}
func (a *agent) DeleteChannel(ctx context.Context, id messaging.QueueID, opts messaging.DeleteChannelOptions) error {
	return a.broker.deleteChannel(ctx, a, id, opts)
}

func (b *broker) deleteChannel(ctx context.Context, a *agent, id messaging.QueueID, opts messaging.DeleteChannelOptions) error {
	ctx, finish, err := b.begin(ctx)
	if err != nil {
		return err
	}
	defer finish()
	op, c, err := b.channelAccess(ctx, a, messaging.DeleteChannelOperation, id)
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
		err = messaging.ErrChannelClosing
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
			b.emit(ctx, event(op, messaging.ChannelReopened))
		}
	}()
	b.emit(ctx, event(op, messaging.ChannelClosing))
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
		e := event(op, messaging.ChannelDeleted)
		e.Count = count
		e.Bytes = bytes
		b.emit(ctx, e)
		return nil
	}
}
