package sdk

import (
	"context"
	"fmt"

	"github.com/tfukaza/zenloop/sdk/messaging"
)

// Inbox returns this agent's broker routing identity, or empty when unbound.
func (a *Session) Inbox() messaging.QueueID {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.inbox == nil {
		return ""
	}
	return a.inbox.Inbox()
}

// beginMessaging admits an identity-bound operation into both owners' lifetimes.
// runtime.mu fences new workers against shutdown; agent.mu fences deletion.
func (a *Session) beginMessaging(ctx context.Context) (messaging.Agent, context.Context, func(), error) {
	if ctx == nil {
		return nil, nil, nil, errNilContext
	}
	s := a.session
	s.mu.Lock()
	a.mu.Lock()
	err := a.lifecycleErrorLocked(agentFirst)
	switch {
	case err != nil:
	case ctx.Err() != nil:
		err = ctx.Err()
	case a.inbox == nil:
		err = messaging.ErrUnsupported
	}
	if err != nil {
		a.mu.Unlock()
		s.mu.Unlock()
		return nil, nil, nil, err
	}
	inbox := a.inbox
	s.workers.Add(1)
	a.workers.Add(1)
	a.mu.Unlock()
	s.mu.Unlock()
	opCtx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(a.ctx, cancel)
	return inbox, opCtx, func() {
		stop()
		cancel()
		a.workers.Done()
		s.workers.Done()
	}, nil
}

// Send admits a direct message to the agent with the given ID. Its receipt
// confirms admission, not recipient processing.
func (a *Session) Send(ctx context.Context, agentID string, out messaging.Outgoing) (messaging.Receipt, error) {
	inbox, ctx, finish, err := a.beginMessaging(ctx)
	if err != nil {
		return messaging.Receipt{}, err
	}
	defer finish()
	return inbox.Send(ctx, agentID, out)
}

// Publish admits a message to the subscribers of a channel. Its receipt
// confirms admission, not recipient processing.
func (a *Session) Publish(ctx context.Context, channelID messaging.QueueID, out messaging.Outgoing) (messaging.Receipt, error) {
	inbox, ctx, finish, err := a.beginMessaging(ctx)
	if err != nil {
		return messaging.Receipt{}, err
	}
	defer finish()
	return inbox.Publish(ctx, channelID, out)
}

// CreateChannel creates a named channel and subscribes this agent as its owner.
func (a *Session) CreateChannel(ctx context.Context, name string, opts messaging.ChannelOptions) (messaging.QueueID, error) {
	inbox, ctx, finish, err := a.beginMessaging(ctx)
	if err != nil {
		return "", err
	}
	defer finish()
	id, err := inbox.CreateChannel(ctx, name, opts)
	if err == nil {
		a.observeChannel(id, name, false)
	}
	return id, err
}

// Subscribe joins an existing named channel through the broker's authorization policy.
func (a *Session) Subscribe(ctx context.Context, name string, opts messaging.ChannelOptions) (messaging.QueueID, error) {
	inbox, ctx, finish, err := a.beginMessaging(ctx)
	if err != nil {
		return "", err
	}
	defer finish()
	id, err := inbox.Subscribe(ctx, name, opts)
	if err == nil {
		a.observeChannel(id, name, false)
	}
	return id, err
}

// Unsubscribe leaves a channel and discards this member's unread copies. It
// waits for affected saves; cancellation preserves membership until commit.
func (a *Session) Unsubscribe(ctx context.Context, channelID messaging.QueueID) error {
	inbox, ctx, finish, err := a.beginMessaging(ctx)
	if err != nil {
		return err
	}
	defer finish()
	return inbox.Unsubscribe(ctx, channelID)
}

// Channels lists named channels visible through this agent's authorization policy.
func (a *Session) Channels(ctx context.Context) ([]messaging.ChannelInfo, error) {
	inbox, ctx, finish, err := a.beginMessaging(ctx)
	if err != nil {
		return nil, err
	}
	defer finish()
	a.mu.Lock()
	version := a.runtimeChannelVersion
	a.mu.Unlock()
	channels, err := inbox.Channels(ctx)
	if err == nil {
		a.mu.Lock()
		if a.runtimeChannelVersion == version {
			a.runtimeChannels = make(map[string]RuntimeCatalogFact, len(channels))
			a.runtimeChannelsListed = true
			for _, channel := range channels {
				fact := channelFact(channel.ID, channel.Name)
				a.runtimeChannels[fact.Key] = fact
			}
			a.runtimeChannelVersion++
		}
		a.mu.Unlock()
	}
	return channels, err
}

// DeleteChannel uses agent authorization, which defaults to the original owner's
// registration. Unread messages require explicit Discard; inboxes cannot be deleted.
func (a *Session) DeleteChannel(ctx context.Context, channelID messaging.QueueID, opts messaging.DeleteChannelOptions) error {
	inbox, ctx, finish, err := a.beginMessaging(ctx)
	if err != nil {
		return err
	}
	defer finish()
	err = inbox.DeleteChannel(ctx, channelID, opts)
	if err == nil {
		a.observeChannel(channelID, "", true)
	}
	return err
}

// PeekMessages inspects this agent's inbox without draining it. Count and body
// byte budgets must be positive and no greater than session delivery limits.
// Like broker Peek, it does not wait, even when opts.Wait is true.
func (a *Session) PeekMessages(ctx context.Context, opts messaging.ReadOptions) ([]messaging.Message, error) {
	limits := a.session.delivery.Limits
	if opts.MaxMessages <= 0 || opts.MaxMessages > limits.MaxMessages || opts.MaxBytes <= 0 || opts.MaxBytes > limits.MaxBytes {
		return nil, fmt.Errorf("%w: inspection exceeds delivery limits", messaging.ErrInvalidArgument)
	}
	inbox, ctx, finish, err := a.beginMessaging(ctx)
	if err != nil {
		return nil, err
	}
	defer finish()
	return inbox.Peek(ctx, opts)
}
