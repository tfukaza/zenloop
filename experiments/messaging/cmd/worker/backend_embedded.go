//go:build embeddedonly

package main

import (
	"context"
	"fmt"

	messaging "github.com/tfukaza/zenloop/experiments/messaging"
)

func newQueue(_ context.Context, mode, _, _ string, names []string, l messaging.Limits) (messaging.Queue, error) {
	if mode != "embedded" {
		return nil, fmt.Errorf("local-only worker does not support %q", mode)
	}
	return messaging.NewMemory(names, l)
}
