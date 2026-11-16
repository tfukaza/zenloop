package sdk

import (
	"context"
	"sync"

	"github.com/tfukaza/zenloop/sdk/work"
)

// Subscription coalesces committed state invalidations. Register before reading
// snapshots; notifications carry neither replay nor transactional guarantees.
type Subscription struct {
	Changed   <-chan struct{}
	changes   chan struct{}
	session   *sessionRuntime
	stop      func() bool
	stopOwner func() bool
	once      sync.Once
}

// Subscribe registers an observer without tying session lifetime to the caller.
func (s *sessionRuntime) Subscribe(ctx context.Context) (*Subscription, error) {
	return s.subscribe(ctx, s.root)
}

func (s *sessionRuntime) subscribe(ctx context.Context, owner *Session) (*Subscription, error) {
	if ctx == nil {
		return nil, errNilContext
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.ctx.Err() != nil || owner.ctx.Err() != nil {
		return nil, ErrSessionClosed
	}
	s.observerMu.Lock()
	defer s.observerMu.Unlock()
	changes := make(chan struct{}, 1)
	sub := &Subscription{Changed: changes, changes: changes, session: s}
	if s.observers == nil {
		s.observers = make(map[*Subscription]struct{})
	}
	s.observers[sub] = struct{}{}
	sub.stop = context.AfterFunc(ctx, sub.Close)
	sub.stopOwner = context.AfterFunc(owner.ctx, sub.Close)
	return sub, nil
}

// Close unregisters this subscription. It is safe to call more than once.
func (sub *Subscription) Close() {
	sub.once.Do(func() {
		s := sub.session
		s.observerMu.Lock()
		if _, ok := s.observers[sub]; ok {
			delete(s.observers, sub)
			close(sub.changes)
		}
		if sub.stopOwner != nil {
			sub.stopOwner()
		}
		if sub.stop != nil {
			sub.stop()
		}
		s.observerMu.Unlock()
	})
}

func (s *sessionRuntime) notifyObservers() {
	s.observerMu.Lock()
	defer s.observerMu.Unlock()
	for sub := range s.observers {
		select {
		case sub.changes <- struct{}{}:
		default:
		}
	}
}

func (s *sessionRuntime) closeObservers() {
	s.observerMu.Lock()
	defer s.observerMu.Unlock()
	for sub := range s.observers {
		select {
		case sub.changes <- struct{}{}:
		default:
		}
		close(sub.changes)
		if sub.stopOwner != nil {
			sub.stopOwner()
		}
		if sub.stop != nil {
			sub.stop()
		}
		delete(s.observers, sub)
	}
}

// Work retrieves retained background work, including completed invocations.
func (s *sessionRuntime) Work(id string) (work.Handle, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, h := range s.work {
		if h.ID() == id {
			return h, true
		}
	}
	return nil, false
}
