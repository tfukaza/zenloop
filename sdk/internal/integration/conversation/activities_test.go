package conversation_test

import (
	"context"
	"slices"
	"testing"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/internal/integration/testkit"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/model"
)

func TestAgentActivitiesTrackOverlappingWork(t *testing.T) {
	ctx := testkit.DeliveryContext(t)
	backend := testkit.LifecycleBroker(t)
	sender := testkit.DeliverySender(t, backend)
	broker := peekGateBroker{Broker: backend, entered: make(chan chan struct{})}
	delivery := make(chan sdk.AgentSnapshot, 1)
	modelEntered, modelRelease := make(chan struct{}), make(chan struct{})
	var session *sdk.Session
	session = testkit.NewDeliverySession(t, &sdk.Agent{
		Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(ctx context.Context, _ model.Request) (model.Response, error) {
			close(modelEntered)
			select {
			case <-modelRelease:
				return testkit.Completion("done"), nil
			case <-ctx.Done():
				return model.Response{}, ctx.Err()
			}
		})},
		Callbacks: sdk.AgentCallbacks{BeforeDelivery: []sdk.BeforeDeliveryCallback{func(sdk.DeliveryContext) error {
			delivery <- session.Snapshot()
			return nil
		}}},
	}, sdk.SessionConfig{Messaging: broker, Delivery: sdk.DeliveryConfig{DisableIdleWakeup: true}})

	testkit.PublishDelivery(t, sender, session, "queued message", messaging.Normal)
	if err := session.Start("start"); err != nil {
		t.Fatal(err)
	}
	select {
	case snapshot := <-delivery:
		want := []sdk.AgentActivity{sdk.AgentActivityProcessingQueue, sdk.AgentActivityReadingInbox, sdk.AgentActivityRunningTask}
		if snapshot.Status != sdk.AgentRunning || !slices.Equal(snapshot.Activities, want) {
			t.Fatalf("during delivery: status=%s activities=%v, want running and %v", snapshot.Status, snapshot.Activities, want)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	select {
	case <-modelEntered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	subscription, err := session.Observe(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer subscription.Close()
	peekDone := make(chan error, 2)
	startPeek := func() chan struct{} {
		t.Helper()
		go func() {
			_, err := session.PeekMessages(ctx, messaging.ReadOptions{MaxMessages: 1, MaxBytes: 1024})
			peekDone <- err
		}()
		select {
		case release := <-broker.entered:
			return release
		case <-ctx.Done():
			t.Fatal(ctx.Err())
			return nil
		}
	}
	checkPeeks := func() {
		t.Helper()
		want := []sdk.AgentActivity{sdk.AgentActivityCallingModel, sdk.AgentActivityReadingInbox, sdk.AgentActivityRunningTask}
		snapshot := session.Snapshot()
		if snapshot.Status != sdk.AgentRunning || !slices.Equal(snapshot.Activities, want) {
			t.Fatalf("during model and peek: status=%s activities=%v, want running and %v", snapshot.Status, snapshot.Activities, want)
		}
	}
	first, second := startPeek(), startPeek()
	select {
	case <-subscription.Changed:
	case <-ctx.Done():
		t.Fatal("inbox activity did not invalidate the snapshot")
	}
	checkPeeks()
	close(first)
	if err := <-peekDone; err != nil {
		t.Fatal(err)
	}
	checkPeeks()
	close(second)
	if err := <-peekDone; err != nil {
		t.Fatal(err)
	}
	want := []sdk.AgentActivity{sdk.AgentActivityCallingModel, sdk.AgentActivityRunningTask}
	if got := session.Snapshot().Activities; !slices.Equal(got, want) {
		t.Fatalf("after both peeks: activities=%v, want %v", got, want)
	}
	close(modelRelease)
	if _, err := session.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if snapshot := session.Snapshot(); snapshot.Status != sdk.AgentIdle || len(snapshot.Activities) != 0 {
		t.Fatalf("after completion: status=%s activities=%v", snapshot.Status, snapshot.Activities)
	}
}

type peekGateBroker struct {
	messaging.Broker
	entered chan chan struct{}
}

func (b peekGateBroker) Register(ctx context.Context, id string) (messaging.Agent, error) {
	agent, err := b.Broker.Register(ctx, id)
	if err != nil {
		return nil, err
	}
	return peekGateAgent{Agent: agent, entered: b.entered}, nil
}

type peekGateAgent struct {
	messaging.Agent
	entered chan chan struct{}
}

func (a peekGateAgent) Peek(ctx context.Context, opts messaging.ReadOptions) ([]messaging.Message, error) {
	release := make(chan struct{})
	select {
	case a.entered <- release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	select {
	case <-release:
		return a.Agent.Peek(ctx, opts)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
