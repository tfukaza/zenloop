package sdk

import (
	"context"
	"sync"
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

// Observe registers coalesced state invalidations until the caller or this session closes.
// Shared runtime changes may cause extra notifications; read this session's scoped snapshots.
func (a *Session) Observe(ctx context.Context) (*Subscription, error) {
	return a.session.subscribe(ctx, a)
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
	if err := owner.lifecycleError(sessionFirst); err != nil {
		return nil, err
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
