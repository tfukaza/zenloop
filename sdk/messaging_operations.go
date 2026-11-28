package sdk

import (
	"context"
	"fmt"

	"github.com/tfukaza/zenloop/sdk/messaging"
)

// beginMessaging admits an identity-bound operation into both owners' lifetimes.
// runtime.mu fences new workers against shutdown; agent.mu fences deletion.
func (a *Session) beginMessaging(ctx context.Context) (messaging.Agent, context.Context, func(), error) {
	if ctx == nil {
		return nil, nil, nil, errNilContext
	}
	s := a.session
	s.mu.Lock()
	a.mu.Lock()
	var err error
	switch {
	case a.deleting:
		err = ErrAgentDeleted
	case s.closed || s.ctx.Err() != nil:
		err = ErrSessionClosed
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

// Publish admits a message using this agent's identity, not a caller-supplied
// sender. Its receipt confirms admission, not recipient processing.
func (a *Session) Publish(ctx context.Context, to messaging.QueueID, out messaging.Outgoing) (messaging.Receipt, error) {
	inbox, ctx, finish, err := a.beginMessaging(ctx)
	if err != nil {
		return messaging.Receipt{}, err
	}
	defer finish()
	return inbox.Publish(ctx, to, out)
}

// Subscribe joins a named channel, creating it under the broker's ordinary
// authorization, ownership and capacity rules when it does not exist.
func (a *Session) Subscribe(ctx context.Context, name string, opts messaging.ChannelOptions) (messaging.QueueID, error) {
	inbox, ctx, finish, err := a.beginMessaging(ctx)
	if err != nil {
		return "", err
	}
	defer finish()
	return inbox.Subscribe(ctx, name, opts)
}

// Unsubscribe leaves a channel and discards this member's unread copies. It
// waits for affected saves; cancellation preserves membership until commit.
func (a *Session) Unsubscribe(ctx context.Context, queue messaging.QueueID) error {
	inbox, ctx, finish, err := a.beginMessaging(ctx)
	if err != nil {
		return err
	}
	defer finish()
	return inbox.Unsubscribe(ctx, queue)
}

// Queues lists named channels visible through this agent's authorization policy.
func (a *Session) Queues(ctx context.Context) ([]messaging.QueueInfo, error) {
	inbox, ctx, finish, err := a.beginMessaging(ctx)
	if err != nil {
		return nil, err
	}
	defer finish()
	return inbox.Queues(ctx)
}

// DeleteQueue uses agent authorization, which defaults to the original owner's
// registration. Unread messages require explicit Discard; inboxes cannot be deleted.
func (a *Session) DeleteQueue(ctx context.Context, queue messaging.QueueID, opts messaging.DeleteOptions) error {
	inbox, ctx, finish, err := a.beginMessaging(ctx)
	if err != nil {
		return err
	}
	defer finish()
	return inbox.DeleteQueue(ctx, queue, opts)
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

// DeliverPending commits one bounded broker batch to history without running a
// model. It requires an idle, valid, nonstopped agent and honors delivery callbacks,
// but bypasses idle wake policy. Zero means empty or deferred. Count reports
// saved messages even if broker finalization then fails; that error fences the
// agent against retry. Independent new arrivals may still trigger enabled wakeups.
func (a *Session) DeliverPending(ctx context.Context) (int, error) {
	_, ctx, finish, err := a.beginMessaging(ctx)
	if err != nil {
		return 0, err
	}
	defer finish()
	if err := a.wake(ctx); err != nil {
		return 0, err
	}
	a.mu.Lock()
	switch {
	case a.sleeping || a.active != nil || a.editing != nil || a.scheduling:
		err = ErrBusy
	case a.failed:
		err = ErrAgentFailed
	case a.suppressResume:
		err = ErrAgentStopped
	default:
		err = a.history.validate()
	}
	if err == nil {
		a.scheduling = true
	}
	a.mu.Unlock()
	if err != nil {
		return 0, err
	}
	defer func() {
		a.mu.Lock()
		a.scheduling = false
		a.mu.Unlock()
		a.session.signal()
	}()
	return a.deliverBatch(ctx, "", ExplicitDelivery, false)
}
