package sdk

import (
	"context"
	"fmt"
	"strings"

	"github.com/tfukaza/zenloop/sdk/wordid"
)

// NewID allocates a readable identifier in the session's identity namespace.
// A messaging session without durable IDs uses its broker's authority. Allocation may perform I/O;
// cancellation or authority failure returns an error, never a local fallback.
func (s *sessionRuntime) NewID(ctx context.Context, prefix string) (string, error) {
	if ctx == nil {
		return "", errNilContext
	}
	s.mu.Lock()
	if s.closed || s.ctx.Err() != nil {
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

func agentIDPrefix(name string) string {
	if strings.TrimSpace(name) == "" {
		return "agent"
	}
	return name
}

func agentIdentity(id string) string {
	var b strings.Builder
	b.WriteString("<agent-identity>\nYour unique agent name is ")
	writePromptText(&b, id)
	b.WriteString(".\nUse this exact identifier when referring to yourself.\n</agent-identity>")
	return b.String()
}

// identityAllocationError distinguishes local admission failure from provider failure.
type identityAllocationError struct{ err error }

func (e *identityAllocationError) Error() string { return e.err.Error() }
func (e *identityAllocationError) Unwrap() error { return e.err }
