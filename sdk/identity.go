package sdk

import (
	"context"
	"crypto/rand"
	"fmt"
	"strings"

	"github.com/tfukaza/zenloop/sdk/wordid"
)

func newInternalID() string { return rand.Text() }

// NewID allocates a readable identifier in the session's identity namespace.
// A messaging session without durable IDs uses its broker's authority. Allocation may perform I/O;
// cancellation or authority failure returns an error, never a local fallback.
func (s *sessionRuntime) NewID(ctx context.Context, prefix string) (string, error) {
	if ctx == nil {
		return "", errNilContext
	}
	s.mu.Lock()
	if s.closedLocked() {
		s.mu.Unlock()
		return "", ErrSessionClosed
	}
	s.workers.Add(1)
	s.mu.Unlock()
	defer s.workers.Done()
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(s.ctx, cancel)
	defer cancel()
	defer stop()
	if s.durableIDs {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		return wordid.Prefix(prefix, newInternalID()), nil
	}
	id, err := s.ids.Next(ctx, prefix)
	if err != nil {
		return "", fmt.Errorf("allocate identity: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return id, nil
}

// NewID allocates an identity within the shared runtime.
func (a *Session) NewID(ctx context.Context, prefix string) (string, error) {
	return a.session.NewID(ctx, prefix)
}

func agentIDPrefix(name string) string {
	if strings.TrimSpace(name) == "" {
		return "agent"
	}
	return name
}
