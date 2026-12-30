// Package lifecycle owns the state transitions for agent teardown.
package lifecycle

import "context"

// Teardown tracks whether a close or deletion owns an agent's cleanup.
// The agent lock guards transitions and reads of the flags. Completion
// channels are created with the agent and can be waited on without the lock.
type Teardown struct {
	closing  bool
	deleting bool
	closed   chan struct{}
	deleted  chan struct{}
}

func NewTeardown() Teardown {
	return Teardown{closed: make(chan struct{}), deleted: make(chan struct{})}
}

// BeginClose claims cleanup if neither close nor deletion owns it.
func (t *Teardown) BeginClose() bool {
	if t.closing || t.deleting {
		return false
	}
	t.closing = true
	return true
}

// BeginDelete claims deletion. If a close already owns cleanup, deletion
// must wait for Closed before doing its remaining work.
func (t *Teardown) BeginDelete() (started, closing bool) {
	if t.deleting {
		return false, false
	}
	t.deleting = true
	return true, t.closing
}

func (t *Teardown) Closing() bool { return t.closing }

func (t *Teardown) Deleting() bool { return t.deleting }

// Ending reports whether close or deletion still has work to finish.
func (t *Teardown) Ending() bool {
	var done <-chan struct{}
	switch {
	case t.deleting:
		done = t.deleted
	case t.closing:
		done = t.closed
	default:
		return false
	}
	select {
	case <-done:
		return false
	default:
		return true
	}
}

// Closed is the completion boundary for this agent's cleanup.
func (t *Teardown) Closed() <-chan struct{} { return t.closed }

func (t *Teardown) Deleted() <-chan struct{} { return t.deleted }

func (t *Teardown) FinishClose() { close(t.closed) }

// FinishDelete also completes cleanup when deletion owned it from the start.
func (t *Teardown) FinishDelete(closing bool) {
	close(t.deleted)
	if !closing {
		close(t.closed)
	}
}

// Wait returns a completion that has already happened even if the waiter
// was canceled before it arrived.
func Wait(ctx context.Context, done <-chan struct{}) error {
	select {
	case <-done:
		return nil
	default:
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
