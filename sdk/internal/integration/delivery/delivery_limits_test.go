package delivery_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/internal/integration/testkit"
	"github.com/tfukaza/zenloop/sdk/model"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/messaging/embedded"
)

func TestOversizedFormattedDeliveryRetainsQueueAndHistory(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	broker, err := embedded.New(t.Context(), messaging.Config{Limits: messaging.Limits{
		MaxAgents: 2, MaxChannels: 1, MaxPendingMessages: 2, MaxPendingBytes: 4096,
		MaxInboxMessages: 2, MaxInboxBytes: 4096, MaxMessageBytes: 1024,
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = broker.Close(context.Background()) })
	sender, err := broker.Register(ctx, "sender")
	if err != nil {
		t.Fatal(err)
	}
	session, err := sdk.NewSession(t.Context(),

		&sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) {
			t.Error("unexpected inference during rejected manual delivery")
			return model.Response{}, nil
		})}}, sdk.SessionConfig{
			WorkingDir: t.TempDir(), Messaging: broker,
			WorkQueue: sdk.WorkQueueConfig{DisableIdleWakeup: true, Limits: sdk.WorkQueueLimits{MaxRenderedBytes: 1024}},
		})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close(context.Background()) })
	body := strings.Repeat("s", 1024)
	receipt, err := sender.Send(ctx, session.ID(), messaging.Outgoing{Body: body})
	if err != nil {
		t.Fatal(err)
	}
	consumed, err := session.DeliverPending(ctx)
	if consumed != 0 || !errors.Is(err, messaging.ErrTooLarge) {
		t.Fatalf("oversized formatted delivery: consumed=%d err=%v", consumed, err)
	}
	if history := session.History(); history.Len() != 0 {
		t.Errorf("failed delivery changed history: %+v", history)
	}
	pending, err := session.PeekMessages(ctx, messaging.ReadOptions{MaxMessages: 2, MaxBytes: 4096})
	if err != nil || len(pending) != 1 || pending[0].ID != receipt.MessageID || pending[0].Body != body {
		t.Errorf("failed delivery lost queue contents: %+v, err=%v", pending, err)
	}
}
