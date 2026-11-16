//go:build !embeddedonly

package main

import (
	"context"
	"fmt"

	messaging "github.com/tfukaza/zenloop/experiments/messaging"
)

func newQueue(ctx context.Context, mode, address, namespace string, names []string, l messaging.Limits) (messaging.Queue, error) {
	switch mode {
	case "embedded":
		return messaging.NewMemory(names, l)
	case "valkey-default", "valkey-tuned":
		return messaging.NewValkey(ctx, messaging.ValkeyConfig{Address: address, Namespace: namespace, Inboxes: names, Limits: l, Tuned: mode == "valkey-tuned"})
	default:
		return nil, fmt.Errorf("unknown backend %q", mode)
	}
}
