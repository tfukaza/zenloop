// Package agentlifetime owns the cancellation and completion of one agent.
package agentlifetime

import (
	"context"
	"sync"
)

// Lifetime is initialized before the agent is published. The runtime fences
// admission before waiting for InFlight, and finishes once cleanup has ended.
type Lifetime struct {
	Context  context.Context
	InFlight sync.WaitGroup
	cancel   context.CancelFunc
	done     chan struct{}
}

// New derives the agent's lifetime from its parent.
func New(parent context.Context) Lifetime {
	ctx, cancel := context.WithCancel(parent)
	return Lifetime{Context: ctx, cancel: cancel, done: make(chan struct{})}
}

// Cancel signals the agent's work to stop.
func (l *Lifetime) Cancel() { l.cancel() }

// Done signals the completion of the agent's cleanup.
func (l *Lifetime) Done() <-chan struct{} { return l.done }

// Finish publishes cleanup completion. Only the teardown owner calls it.
func (l *Lifetime) Finish() { close(l.done) }
