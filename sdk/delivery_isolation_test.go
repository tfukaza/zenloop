package sdk_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/model"
)

func TestIdleDeliveryDoesNotBlockOtherAgents(t *testing.T) {
	ctx := deliveryContext(t)
	broker := lifecycleBroker(t)
	sender := deliverySender(t, broker)
	entered, release := make(chan struct{}), make(chan struct{})
	var unblock sync.Once
	defer unblock.Do(func() { close(release) })
	var active, maxActive, decisions atomic.Int32
	progressed := make(chan struct{}, 1)
	reconsidered := make(chan struct{})
	wake := func(c sdk.DeliveryContext) (bool, error) {
		if c.Agent.Name != "slow" {
			return true, nil
		}
		running := active.Add(1)
		defer active.Add(-1)
		for previous := maxActive.Load(); running > previous; previous = maxActive.Load() {
			if maxActive.CompareAndSwap(previous, running) {
				break
			}
		}
		decision := decisions.Add(1)
		if decision == 2 {
			close(reconsidered)
		}
		if decision == 1 {
			close(entered)
			select {
			case <-release:
			case <-c.Done():
				return false, c.Err()
			}
		}
		return false, nil
	}
	worker := &sdk.Agent{Name: "worker", Description: "independent worker", Parameters: agentctx.AgentParameters{Model: modelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		if strings.Contains(historyText(r.Messages()), "independent-delivery") {
			select {
			case progressed <- struct{}{}:
			default:
			}
		}
		return completion("done"), nil
	})}}
	var slowCalls atomic.Int32
	slowDefinition := &sdk.Agent{Name: "slow", Description: "defers inbox work", Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) {
		slowCalls.Add(1)
		return completion("slow ready"), nil
	})}, Callbacks: sdk.AgentCallbacks{ShouldWake: wake}}
	root := &sdk.Agent{Name: "lead", Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) { return completion("root ready"), nil })}, Subagents: []*sdk.Agent{slowDefinition, worker}}
	s := newDeliverySession(t, root, sdk.SessionConfig{Messaging: broker})
	slow, initialSlow, err := sdk.SpawnForTest(s, "slow", "ready", sdk.SpawnOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := initialSlow.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	child, task, err := sdk.SpawnForTest(s, "worker", "ready", sdk.SpawnOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := task.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	first := publishDelivery(t, sender, slow, "blocked-batch", messaging.Normal)
	awaitSignal(t, entered, "slow wake callback")
	second := publishDelivery(t, sender, slow, "another-arrival", messaging.Normal)
	publishDelivery(t, sender, child, "independent-delivery", messaging.Normal)
	select {
	case <-progressed:
	case <-ctx.Done():
		t.Fatal("blocked sibling callback prevented independent child progress")
	}
	if maxActive.Load() != 1 {
		t.Fatalf("overlapping callbacks for same agent: %d", maxActive.Load())
	}
	unblock.Do(func() { close(release) })
	awaitSignal(t, reconsidered, "new arrival reconsidered after reservation")
	if err := s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if maxActive.Load() != 1 || decisions.Load() != 2 {
		t.Fatalf("reservation handling max=%d decisions=%d", maxActive.Load(), decisions.Load())
	}
	if slowCalls.Load() != 1 || len(slow.Tasks()) != 1 {
		t.Fatalf("deferred sibling started unexpected work: calls=%d tasks=%d", slowCalls.Load(), len(slow.Tasks()))
	}
	pending, err := slow.PeekMessages(ctx, messaging.ReadOptions{MaxMessages: 2, MaxBytes: 1024})
	if err != nil || len(pending) != 2 || pending[0].ID != first.MessageID || pending[1].ID != second.MessageID {
		t.Fatalf("deferred sibling lost pending messages: %+v %v", pending, err)
	}
}

func TestIdleDeliveryWorkerJoinsShutdown(t *testing.T) {
	for _, action := range []string{"close", "delete"} {
		t.Run(action, func(t *testing.T) {
			ctx := deliveryContext(t)
			broker := lifecycleBroker(t)
			sender := deliverySender(t, broker)
			entered, canceled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
			var unblock sync.Once
			defer unblock.Do(func() { close(release) })
			observed := make(chan sdk.DeliveryResultContext, 1)
			s := newDeliverySession(t, &sdk.Agent{Callbacks: sdk.AgentCallbacks{
				BeforeDelivery: []sdk.BeforeDeliveryCallback{func(c sdk.DeliveryContext) error {
					close(entered)
					<-c.Done()
					close(canceled)
					<-release
					return c.Err()
				}},
				AfterDelivery: []sdk.AfterDeliveryCallback{func(c sdk.DeliveryResultContext) { observed <- c }},
			}}, sdk.SessionConfig{Messaging: broker})
			publishDelivery(t, sender, s, "cancel-before-save", messaging.Normal)
			awaitSignal(t, entered, "scheduler callback")
			stopped := make(chan error, 1)
			go func() {
				if action == "close" {
					stopped <- s.Close(ctx)
				} else {
					stopped <- s.Delete(ctx)
				}
			}()
			awaitSignal(t, canceled, "scheduler lifetime cancellation")
			select {
			case err := <-stopped:
				t.Fatalf("teardown escaped live callback: %v", err)
			default:
			}
			unblock.Do(func() { close(release) })
			select {
			case outcome := <-observed:
				if outcome.Context.Err() != context.Canceled || outcome.Disposition != sdk.DeliveryFailed || outcome.SavedMessages != 0 || !errors.Is(outcome.Err, context.Canceled) {
					t.Fatalf("canceled observer: %+v", outcome)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			select {
			case err := <-stopped:
				if err != nil {
					t.Fatal(err)
				}
			case <-ctx.Done():
				t.Fatal("teardown did not join scheduler worker")
			}
			if s.History().Len() != 0 {
				t.Fatal("canceled scheduler saved message")
			}
		})
	}
}

func TestIdleDeliveryReservationRechecksNewBackgroundCompletion(t *testing.T) {
	ctx := deliveryContext(t)
	broker := lifecycleBroker(t)
	sender := deliverySender(t, broker)
	wakeEntered, wakeRelease := make(chan struct{}), make(chan struct{})
	aEntered, aRelease := make(chan struct{}), make(chan struct{})
	bProgress, bRelease := make(chan struct{}), make(chan struct{})
	rootResumed := make(chan struct{}, 1)
	var wakeOnce, aOnce, bOnce sync.Once
	defer wakeOnce.Do(func() { close(wakeRelease) })
	defer aOnce.Do(func() { close(aRelease) })
	defer bOnce.Do(func() { close(bRelease) })
	const marker = "unique-child-a-completion"
	childA := &sdk.Agent{Name: "a", Description: "completes while root is reserved", Parameters: agentctx.AgentParameters{Model: modelFunc(func(c context.Context, _ model.Request) (model.Response, error) {
		close(aEntered)
		select {
		case <-aRelease:
			return completion(marker), nil
		case <-c.Done():
			return model.Response{}, c.Err()
		}
	})}}
	var bCalls atomic.Int32
	childB := &sdk.Agent{Name: "b", Description: "proves scheduler progress", Parameters: agentctx.AgentParameters{Model: modelFunc(func(c context.Context, request model.Request) (model.Response, error) {
		switch bCalls.Add(1) {
		case 1:
			return completion("b ready"), nil
		case 2:
			if request.Messages().At(request.Messages().Len()-1).Text() != "independent scheduler work" {
				t.Errorf("sibling request lost submitted work: %+v", request.Messages())
			}
			close(bProgress)
			select {
			case <-bRelease:
				return completion("b finished"), nil
			case <-c.Done():
				return model.Response{}, c.Err()
			}
		default:
			return model.Response{}, errors.New("unexpected sibling request")
		}
	})}}
	s := newDeliverySession(t, &sdk.Agent{
		Parameters: agentctx.AgentParameters{Model: modelFunc(func(_ context.Context, request model.Request) (model.Response, error) {
			text := historyText(request.Messages())
			if strings.Contains(text, marker) {
				if strings.Count(text, marker) != 1 {
					t.Errorf("background completion duplicated in root request: %+v", request.Messages())
				}
				select {
				case rootResumed <- struct{}{}:
				default:
				}
			}
			return completion("root ready"), nil
		})}, Subagents: []*sdk.Agent{childA, childB}, Callbacks: sdk.AgentCallbacks{ShouldWake: func(c sdk.DeliveryContext) (bool, error) {
			close(wakeEntered)
			select {
			case <-wakeRelease:
				return false, nil
			case <-c.Done():
				return false, c.Err()
			}
		}},
	}, sdk.SessionConfig{Messaging: broker})
	b, initial, err := sdk.SpawnForTest(s, "b", "ready", sdk.SpawnOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := initial.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	_, completing, err := sdk.SpawnForTest(s, "a", "complete later", sdk.SpawnOptions{})
	if err != nil {
		t.Fatal(err)
	}
	awaitSignal(t, aEntered, "child a blocked model")
	publishDelivery(t, sender, s, "deferred inbox input", messaging.Normal)
	awaitSignal(t, wakeEntered, "root wake callback")
	aOnce.Do(func() { close(aRelease) })
	if _, err := completing.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	message := "independent scheduler work"
	handle, err := b.Submit(ctx, sdk.Operation{Message: &message})
	if err != nil {
		t.Fatal(err)
	}
	awaitSignal(t, bProgress, "scheduler passed reserved root")
	wakeOnce.Do(func() { close(wakeRelease) })
	awaitSignal(t, rootResumed, "root reconsidered child completion after reservation")
	bOnce.Do(func() { close(bRelease) })
	bTask, err := handle.Wait(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bTask.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
}
