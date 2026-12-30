// Package identity selects the authorities used for SDK runtime IDs.
package identity

import (
	"context"
	"crypto/rand"
	"fmt"
	"strings"

	"github.com/tfukaza/zenloop/sdk/wordid"
)

// Allocators separates session and task IDs from tool call IDs. Tool calls
// always use the readable authority, including in sessions with checkpoints.
type Allocators struct {
	Session wordid.Allocator
	Tool    wordid.Allocator
}

func New(reserve func(context.Context, int) ([]string, error), durable bool) Allocators {
	readable := wordid.Local()
	if reserve != nil {
		readable = wordid.NewAllocator(reserve)
	}
	var session wordid.Allocator = sessionAllocator{readable: readable}
	if durable {
		session = durableAllocator{}
	}
	return Allocators{Session: session, Tool: readable}
}

type sessionAllocator struct {
	readable wordid.Allocator
}

func (a sessionAllocator) Next(ctx context.Context, prefix string) (string, error) {
	id, err := a.readable.Next(ctx, prefix)
	if err != nil {
		return "", fmt.Errorf("allocate identity: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return id, nil
}

type durableAllocator struct{}

func (durableAllocator) Next(ctx context.Context, prefix string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return wordid.Prefix(prefix, Opaque()), nil
}

// Opaque allocates an ID for SDK bookkeeping and durable runtime objects.
func Opaque() string { return rand.Text() }

// AgentPrefix returns the name used when allocating an agent's instance ID.
func AgentPrefix(name string) string {
	if strings.TrimSpace(name) == "" {
		return "agent"
	}
	return name
}
