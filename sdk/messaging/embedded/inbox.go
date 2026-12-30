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

func (a *agent) beginRead(ctx context.Context, kind messaging.Operation) (messaging.OperationContext, func(), error) {
	b := a.broker
	ctx, finish, err := b.begin(ctx)
	if err != nil {
		return messaging.OperationContext{}, nil, err
	}
	op := messaging.OperationContext{Context: ctx, Operation: kind, AgentID: a.id, RecipientID: a.id, Queue: a.queue}
	b.mu.Lock()
	err = a.valid(ctx)
	b.mu.Unlock()
	if err != nil {
		err = b.reject(op, err)
		finish()
		return messaging.OperationContext{}, nil, err
	}
	return op, finish, nil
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

func validateRead(opts messaging.ReadOptions) error {
	if opts.MaxMessages < 1 || opts.MaxBytes < 1 {
		return fmt.Errorf("%w: positive read count and bytes required", messaging.ErrInvalidArgument)
	}
	return nil
}

func (a *agent) Peek(ctx context.Context, opts messaging.ReadOptions) ([]messaging.Message, error) {
	op, finish, err := a.beginRead(ctx, messaging.PeekOperation)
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
	op, finish, err := a.beginRead(ctx, messaging.ConsumeOperation)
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

type fifo struct {
	items []messaging.Message
	head  int
}

func (q *fifo) pending() []messaging.Message { return q.items[q.head:] }

func (q *fifo) remove(n int) {
	clear(q.items[q.head : q.head+n])
	q.head += n
	if q.head == len(q.items) {
		q.items = nil
		q.head = 0
		return
	}
	if q.head >= 64 && q.head >= len(q.items)-q.head {
		remaining := copy(q.items, q.items[q.head:])
		clear(q.items[remaining:])
		q.items = q.items[:remaining]
		q.head = 0
	}
}

type selection struct {
	messages []messaging.Message
	counts   [2]int
	bytes    int
}

// selectBatch counts first, allocating only the selected headers. It stops at
// the first byte-budget boundary rather than skipping to a lower-priority lane.
func (a *agent) selectBatch(opts messaging.ReadOptions, consuming bool) (selection, error) {
	var s selection
	n := 0
	for lane := range a.lanes {
		if lane == 1 && opts.UrgentOnly {
			break
		}
		for _, m := range a.lanes[lane].pending() {
			if consuming {
				if c := a.broker.channels[m.Queue]; c != nil && c.closing {
					return a.snapshot(s), nil
				}
			}
			if n == opts.MaxMessages {
				break
			}
			if len(m.Body) > opts.MaxBytes-s.bytes {
				if n == 0 {
					return s, messaging.ErrBatchTooSmall
				}
				return a.snapshot(s), nil
			}
			s.counts[lane]++
			n++
			s.bytes += len(m.Body)
		}
		if n == opts.MaxMessages {
			break
		}
	}
	return a.snapshot(s), nil
}

func (a *agent) snapshot(s selection) selection {
	n := s.counts[0] + s.counts[1]
	if n == 0 {
		return s
	}
	s.messages = make([]messaging.Message, 0, n)
	for lane, n := range s.counts {
		s.messages = append(s.messages, a.lanes[lane].pending()[:n]...)
	}
	return s
}

func (a *agent) enqueue(m messaging.Message) {
	lane := int(m.Urgency - messaging.Urgent)
	a.lanes[lane].items = append(a.lanes[lane].items, m)
	a.count++
	a.bytes += len(m.Body)
	a.wake()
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

func (a *agent) clear() {
	close(a.notifications)
	a.lanes = [2]fifo{}
	a.members = nil
	a.count = 0
	a.bytes = 0
}

// reserves inspects broker-owned prefixes, never the handler's mutable snapshot.
func (a *agent) reserves(id messaging.QueueID) bool {
	for lane, n := range a.reserved {
		for _, m := range a.lanes[lane].pending()[:n] {
			if m.Queue == id {
				return true
			}
		}
	}
	return false
}

// dropQueue preserves reserved prefixes and FIFO order. Its caller waits for any
// reservation that includes id before removing that channel's unread deliveries.
func (a *agent) dropQueue(id messaging.QueueID) (count, bytes int) {
	for lane := range a.lanes {
		q := &a.lanes[lane]
		pending := q.pending()
		kept := a.reserved[lane]
		for _, m := range pending[kept:] {
			if m.Queue == id {
				count++
				bytes += len(m.Body)
			} else {
				pending[kept] = m
				kept++
			}
		}
		clear(pending[kept:])
		q.items = q.items[:q.head+kept]
		if kept == 0 {
			q.items = nil
			q.head = 0
		}
	}
	a.count -= count
	a.bytes -= bytes
	a.broker.count -= count
	a.broker.bytes -= bytes
	return count, bytes
}
