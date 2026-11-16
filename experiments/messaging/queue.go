// Package messaging contains measurement prototypes, not a supported SDK API.
// Inspired by Kaleado's https://github.com/Kaleado/nqueue and
// https://github.com/Kaleado/nchat; independently implemented in Go.
package messaging

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
)

var (
	ErrFull   = errors.New("queue capacity exceeded")
	ErrClosed = errors.New("queue closed")
	ErrBusy   = errors.New("inbox already has a consumer")
	ErrInbox  = errors.New("unknown inbox")
)

// Message has identical fields and payload accounting in both prototypes.
type Message struct {
	ID     string
	From   string
	Body   string
	SentAt int64
}

// Limits bounds pending messages, including batches in an active handler.
// Bytes count body bytes, not Go/server allocator overhead or inspection copies.
type Limits struct {
	Messages      int
	Bytes         int
	InboxMessages int
	InboxBytes    int
	MessageBytes  int
}

func (l Limits) validate() error {
	if l.Messages <= 0 || l.Bytes <= 0 || l.InboxMessages <= 0 || l.InboxBytes <= 0 || l.MessageBytes <= 0 {
		return errors.New("all queue limits must be positive")
	}
	return nil
}

// Queue supports one owner per inbox. Consume blocks for one batch; a nil handler
// result consumes it. Handler errors retain originals. External writes cannot be
// rolled back; handlers must save atomically or tolerate repeated delivery.
// Close cancels blocked reads; callers join their own consumer goroutines.
type Queue interface {
	Publish(context.Context, string, Message) error
	Peek(context.Context, string, int) ([]Message, error)
	Consume(context.Context, string, int, func(context.Context, []Message) error) error
	Close()
}

type inbox struct {
	items    []Message
	head     int
	bytes    int
	ready    chan struct{}
	consumer atomic.Bool
}

type memoryQueue struct {
	mu           sync.Mutex
	boxes        map[string]*inbox
	limits       Limits
	count, bytes int
	closed       bool
	ctx          context.Context
	cancel       context.CancelFunc
}

// NewMemory allocates inbox metadata lazily sized to the supplied names, no workers.
func NewMemory(names []string, limits Limits) (Queue, error) {
	if err := limits.validate(); err != nil {
		return nil, err
	}
	if err := validateNames(names); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	q := &memoryQueue{boxes: make(map[string]*inbox, len(names)), limits: limits, ctx: ctx, cancel: cancel}
	for _, name := range names {
		if name == "" || q.boxes[name] != nil {
			cancel()
			return nil, errors.New("inbox names must be nonempty and unique")
		}
		q.boxes[name] = &inbox{ready: make(chan struct{})}
	}
	return q, nil
}

func (q *memoryQueue) Publish(ctx context.Context, name string, m Message) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if err := q.check(ctx); err != nil {
		return err
	}
	b := q.boxes[name]
	if b == nil {
		return ErrInbox
	}
	n := len(m.Body)
	l := q.limits
	if n > l.MessageBytes || q.count >= l.Messages || len(b.items)-b.head >= l.InboxMessages || n > l.Bytes-q.bytes || n > l.InboxBytes-b.bytes {
		return ErrFull
	}
	m.Body = strings.Clone(m.Body)
	b.items = append(b.items, m)
	q.count++
	q.bytes += n
	b.bytes += n
	close(b.ready)
	b.ready = make(chan struct{})
	return nil
}

func (q *memoryQueue) check(ctx context.Context) error {
	if q.closed {
		return ErrClosed
	}
	return ctx.Err()
}

func (q *memoryQueue) Peek(ctx context.Context, name string, max int) ([]Message, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if err := q.check(ctx); err != nil {
		return nil, err
	}
	b := q.boxes[name]
	if b == nil {
		return nil, ErrInbox
	}
	if max < 1 {
		return nil, errors.New("batch size must be positive")
	}
	return append([]Message(nil), b.items[b.head:b.head+min(max, len(b.items)-b.head)]...), nil
}

func (q *memoryQueue) Consume(ctx context.Context, name string, max int, handler func(context.Context, []Message) error) error {
	q.mu.Lock()
	if err := q.check(ctx); err != nil {
		q.mu.Unlock()
		return err
	}
	b := q.boxes[name]
	q.mu.Unlock()
	if b == nil {
		return ErrInbox
	}
	if max < 1 || handler == nil {
		return errors.New("positive batch size and handler required")
	}
	if !b.consumer.CompareAndSwap(false, true) {
		return ErrBusy
	}
	defer func() {
		q.mu.Lock()
		if q.closed {
			b.items = nil
			b.head = 0
		}
		b.consumer.Store(false)
		q.mu.Unlock()
	}()
	callCtx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(q.ctx, cancel)
	defer func() { stop(); cancel() }()
	for {
		q.mu.Lock()
		if err := q.check(callCtx); err != nil {
			q.mu.Unlock()
			return err
		}
		n := min(max, len(b.items)-b.head)
		if n > 0 {
			batch := append([]Message(nil), b.items[b.head:b.head+n]...)
			bytes := 0
			for _, m := range batch {
				bytes += len(m.Body)
			}
			q.mu.Unlock()
			if err := handler(callCtx, batch); err != nil {
				return err
			}
			q.mu.Lock()
			clear(b.items[b.head : b.head+n])
			b.head += n
			b.bytes -= bytes
			q.count -= n
			q.bytes -= bytes
			if b.head == len(b.items) {
				b.items = nil
				b.head = 0
			} else if b.head >= 64 && b.head*2 >= len(b.items) {
				remaining := copy(b.items, b.items[b.head:])
				clear(b.items[remaining:])
				b.items = b.items[:remaining]
				b.head = 0
			}
			q.mu.Unlock()
			return nil
		}
		ready := b.ready
		q.mu.Unlock()
		select {
		case <-callCtx.Done():
			return callCtx.Err()
		case <-ready:
		}
	}
}

func (q *memoryQueue) Close() {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return
	}
	q.closed = true
	q.cancel()
	// Active handlers retain their batch until their caller joins them.
	for _, b := range q.boxes {
		if !b.consumer.Load() {
			b.items = nil
			b.head = 0
		}
	}
}

func validateNames(names []string) error {
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		if name == "" || strings.ContainsAny(name, "{}\r\n") || seen[name] {
			return fmt.Errorf("invalid or duplicate inbox %q", name)
		}
		seen[name] = true
	}
	return nil
}
