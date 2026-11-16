package embedded

import (
	"context"
	"fmt"

	"github.com/tfukaza/zenloop/sdk/messaging"
)

type agent struct {
	broker        *broker
	id            string
	queue         messaging.QueueID
	lanes         [2]fifo
	members       map[messaging.QueueID]*channel
	reserved      [2]int
	count, bytes  int
	busy          bool
	ready         chan struct{}
	notifications chan struct{}
}

func (a *agent) ID() string                     { return a.id }
func (a *agent) Notifications() <-chan struct{} { return a.notifications }

func (a *agent) Inbox() messaging.QueueID { return a.queue }

func (a *agent) valid(ctx context.Context) error {
	if err := a.broker.check(ctx); err != nil {
		return err
	}
	if a.broker.agents[a.id] != a {
		return messaging.ErrUnregistered
	}
	return nil
}

func (a *agent) start(ctx context.Context, kind messaging.Operation, to messaging.QueueID) (messaging.OperationContext, *agent, func(), error) {
	b := a.broker
	ctx, finish, err := b.begin(ctx)
	if err != nil {
		return messaging.OperationContext{}, nil, nil, err
	}
	op := messaging.OperationContext{Context: ctx, Operation: kind, AgentID: a.id, Queue: to}
	b.mu.Lock()
	err = a.valid(ctx)
	recipient := b.queues[to]
	if err == nil && recipient == nil {
		err = messaging.ErrUnknownQueue
	}
	if recipient != nil {
		op.RecipientID = recipient.id
	}
	b.mu.Unlock()
	if err != nil {
		err = b.reject(op, err)
		finish()
		return messaging.OperationContext{}, nil, nil, err
	}
	return op, recipient, finish, nil
}

func (a *agent) authorize(op messaging.OperationContext) error {
	fn := a.broker.cfg.Callbacks.Authorize
	if fn == nil {
		return messaging.DefaultAuthorize(op)
	}
	if err := fn(op); err != nil {
		return fmt.Errorf("authorize callback: %w", err)
	}
	return nil
}

func (a *agent) validateOutgoing(out messaging.Outgoing) error {
	if out.Urgency > messaging.Normal {
		return fmt.Errorf("%w: urgency", messaging.ErrInvalidArgument)
	}
	if len(out.Body) > a.broker.cfg.Limits.MaxMessageBytes {
		return messaging.ErrTooLarge
	}
	return nil
}

func validateRead(opts messaging.ReadOptions) error {
	if opts.MaxMessages < 1 || opts.MaxBytes < 1 {
		return fmt.Errorf("%w: positive read count and bytes required", messaging.ErrInvalidArgument)
	}
	return nil
}

func (a *agent) Peek(ctx context.Context, opts messaging.ReadOptions) ([]messaging.Message, error) {
	op, _, finish, err := a.start(ctx, messaging.PeekOperation, a.queue)
	if err != nil {
		return nil, err
	}
	defer finish()
	b := a.broker
	if err = validateRead(opts); err == nil {
		err = a.authorize(op)
	}
	if err != nil {
		return nil, b.reject(op, err)
	}
	b.mu.Lock()
	err = a.valid(op.Context)
	var s selection
	if err == nil {
		s, err = a.selectBatch(opts, false)
	}
	b.mu.Unlock()
	if err != nil {
		return nil, b.reject(op, err)
	}
	e := event(op, messaging.Inspected)
	e.Count = len(s.messages)
	e.Bytes = s.bytes
	b.emit(op.Context, e)
	return s.messages, nil
}

func (a *agent) Consume(ctx context.Context, opts messaging.ReadOptions, handler messaging.Handler) (int, error) {
	op, _, finish, err := a.start(ctx, messaging.ConsumeOperation, a.queue)
	if err != nil {
		return 0, err
	}
	defer finish()
	b := a.broker
	if err = validateRead(opts); err == nil && handler == nil {
		err = fmt.Errorf("%w: handler is required", messaging.ErrInvalidArgument)
	}
	if err == nil {
		err = a.authorize(op)
	}
	if err != nil {
		return 0, b.reject(op, err)
	}
	b.mu.Lock()
	err = a.valid(op.Context)
	if err == nil && a.busy {
		err = messaging.ErrBusy
	}
	if err != nil {
		b.mu.Unlock()
		return 0, b.reject(op, err)
	}
	a.busy = true
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		a.busy = false
		a.reserved = [2]int{}
		b.notifyChanged()
		b.mu.Unlock()
	}()
	for {
		b.mu.Lock()
		err = a.valid(op.Context)
		var s selection
		if err == nil {
			s, err = a.selectBatch(opts, true)
			a.reserved = s.counts
		}
		b.mu.Unlock()
		if err != nil {
			return 0, b.reject(op, err)
		}
		if len(s.messages) > 0 {
			return a.save(op, s, handler)
		}
		if !opts.Wait {
			return 0, nil
		}
		select {
		case <-op.Done():
			return 0, b.reject(op, b.check(op.Context))
		case <-a.ready:
		}
	}
}

func (a *agent) save(op messaging.OperationContext, s selection, handler messaging.Handler) (int, error) {
	b := a.broker
	if err := b.check(op.Context); err != nil {
		return 0, b.reject(op, err)
	}
	if err := handler(op.Context, s.messages); err != nil {
		err = fmt.Errorf("consume handler: %w", err)
		e := event(op, messaging.ConsumeFailed)
		e.Count = len(s.messages)
		e.Bytes = s.bytes
		e.Err = err
		b.emit(op.Context, e)
		return 0, err
	}
	b.mu.Lock()
	for lane, n := range s.counts {
		a.lanes[lane].remove(n)
	}
	a.reserved = [2]int{}
	b.notifyChanged()
	n := s.counts[0] + s.counts[1]
	a.count -= n
	a.bytes -= s.bytes
	b.count -= n
	b.bytes -= s.bytes
	if a.count == 0 {
		select {
		case <-a.ready:
		default:
		}
	}
	b.mu.Unlock()
	e := event(op, messaging.Consumed)
	e.Count = n
	e.Bytes = s.bytes
	b.emit(op.Context, e)
	return n, nil
}
