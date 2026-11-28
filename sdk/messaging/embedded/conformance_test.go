package embedded_test

import (
	"context"
	"testing"

	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/messaging/embedded"
	"github.com/tfukaza/zenloop/sdk/messaging/messagingtest"
)

func TestMessagingContract(t *testing.T) {
	messagingtest.Run(t, func(t *testing.T, cfg messaging.Config) messaging.Broker {
		b, err := embedded.New(t.Context(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := b.Close(context.Background()); err != nil {
				t.Error(err)
			}
		})
		return b
	})
}
