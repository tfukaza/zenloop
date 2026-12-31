// Package scheduler coordinates runtime wakeups and idle notifications.
package scheduler

import (
	"context"
	"sync"
	"time"
)

// Loop coalesces requests to scan the queue. Its zero value is ready to use.
type Loop struct {
	mu      sync.Mutex
	wake    chan struct{}
	changed chan struct{}
}

func (l *Loop) wakeups() chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.wake == nil {
		l.wake = make(chan struct{}, 1)
	}
	return l.wake
}

// Signal asks the runtime to check for schedulable agents.
func (l *Loop) Signal() {
	select {
	case l.wakeups() <- struct{}{}:
	default:
	}
}

// Changed returns a channel closed on the next idle-state notification.
func (l *Loop) Changed() <-chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.changed == nil {
		l.changed = make(chan struct{})
	}
	return l.changed
}

// Notify wakes idle waiters so they can resample runtime state.
func (l *Loop) Notify() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.changed != nil {
		close(l.changed)
		l.changed = nil
	}
}

// Run services wakeups and hibernation ticks until the runtime ends.
func (l *Loop) Run(ctx context.Context, idleTimeout time.Duration, scan func(), hibernate func(time.Time)) {
	var tick <-chan time.Time
	if idleTimeout > 0 {
		ticker := time.NewTicker(max(time.Millisecond, min(idleTimeout/2, time.Second)))
		defer ticker.Stop()
		tick = ticker.C
	}
	wake := l.wakeups()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tick:
			hibernate(now)
		case <-wake:
			scan()
		}
	}
}
