package testkit

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/messaging/embedded"
)

func LifecycleBroker(t *testing.T) messaging.Broker {
	t.Helper()
	b, err := embedded.New(t.Context(), messaging.Config{Limits: messaging.Limits{MaxAgents: 16, MaxChannels: 16, MaxPendingMessages: 64, MaxPendingBytes: 100000, MaxInboxMessages: 16, MaxInboxBytes: 10000, MaxMessageBytes: 1000}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close(context.Background()) })
	return b
}

type GatedChildRegistration struct {
	messaging.Broker
	Calls    atomic.Int32
	BlockAt  int32
	Entered  chan struct{}
	Canceled chan struct{}
	Release  chan struct{}
}

func (b *GatedChildRegistration) Register(ctx context.Context, id string) (messaging.Agent, error) {
	target := b.BlockAt
	if target == 0 {
		target = 2
	}
	if b.Calls.Add(1) == target {
		close(b.Entered)
		select {
		case <-ctx.Done():
			close(b.Canceled)
			<-b.Release
		case <-b.Release:
		}
	}
	return b.Broker.Register(ctx, id)
}
