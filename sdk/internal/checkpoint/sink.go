// Package checkpoint coordinates durable writes and saved agent identities.
package checkpoint

import (
	"fmt"
	"sync"
)

// Sink serializes writes and fences later commits after the first failure.
type Sink[Record any] struct {
	mu      sync.Mutex
	write   func(Record) error
	failure error
	err     error
}

// New returns nil when the caller has no checkpoint writer.
func New[Record any](write func(Record) error, failure error) *Sink[Record] {
	if write == nil {
		return nil
	}
	return &Sink[Record]{write: write, failure: failure}
}

// Commit writes a transition or returns the first failure.
func (s *Sink[Record]) Commit(record Record) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err == nil {
		if err := s.write(record); err != nil {
			s.err = fmt.Errorf("%w: %w", s.failure, err)
		}
	}
	return s.err
}

// Err returns the checkpoint failure, if any.
func (s *Sink[Record]) Err() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}
