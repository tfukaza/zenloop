package sdk_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/tfukaza/zenloop/internal/tooltest"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
)

func TestDisabledIdleWakeupPreservesActiveUrgentAndNormalBoundaries(t *testing.T) {
	ctx := deliveryContext(t)
	broker := lifecycleBroker(t)
	sender := deliverySender(t, broker)
	entered, release := make(chan struct{}), make(chan struct{})
	secondEntered, secondRelease := make(chan struct{}), make(chan struct{})
	firstFinished := make(chan struct{})
	var unblockSecond sync.Once
	defer unblockSecond.Do(func() { close(secondRelease) })
	var unblock sync.Once
	defer unblock.Do(func() { close(release) })
	var calls atomic.Int32
	native := model.NewReplay("test", "test", "endpoint", []model.JSON{model.NewJSON([]byte(`{}`))})
	s := newDeliverySession(t,
		&sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(_ context.Context, request model.Request) (model.Response, error) {
			n := calls.Add(1)
			switch n {
			case 1:
				joined := historyText(request.Messages())
				if !strings.Contains(joined, "before-start") {
					t.Error("explicit start did not receive idle pending input")
				}
				response := batch(call("work-1", "work"), call("work-2", "second"))
				messageInput := response.Message.Input()
				messageInput.Replay = native
				response.Message = model.NewMessage(messageInput)
				return response, nil
			case 2:
				if request.Messages().Len() < 5 {
					t.Errorf("missing tool/message history: %+v", request.Messages())
					break
				}
				last := request.Messages().At(request.Messages().Len() - 1)
				previous := request.Messages().At(request.Messages().Len() - 2)
				if last.Role() != model.User || !strings.Contains(last.Text(), "urgent-during-tool") || previous.Role() != model.Tool || previous.ToolResults().Len() != 2 || previous.ToolResults().At(0).CallID() != request.Messages().At(request.Messages().Len()-3).ToolCalls().At(0).ID() || previous.ToolResults().At(1).CallID() != request.Messages().At(request.Messages().Len()-3).ToolCalls().At(1).ID() || request.Messages().At(request.Messages().Len()-3).ToolCalls().At(0).ProviderID() != "work-1" || request.Messages().At(request.Messages().Len()-3).ToolCalls().At(1).ProviderID() != "work-2" {
					t.Errorf("urgent input split tool batch: %+v", request.Messages())
				}
				if strings.Contains(historyText(request.Messages()), "normal-during-tool") {
					t.Error("normal input arrived before completion")
				}
				if request.Messages().At(request.Messages().Len()-3).Replay().Equal(native) == false {
					t.Error("native replay lost at delivery boundary")
				}
			case 3:
				if !strings.Contains(request.Messages().At(request.Messages().Len()-1).Text(), "normal-during-tool") {
					t.Errorf("normal input missing after completion: %+v", request.Messages())
				}
			default:
				t.Errorf("unexpected provider call %d", n)
			}
			return completion("done"), nil
		})}, Tools: []tool.Tool{tooltest.Fixture{Spec: spec("work"), Fn: func(c tool.Context, _ json.RawMessage) (json.RawMessage, error) {
			close(entered)
			select {
			case <-release:
				close(firstFinished)
				return tool.Text("result"), nil
			case <-c.Done():
				return nil, c.Err()
			}
		}}, tooltest.Fixture{Spec: spec("second"), Fn: func(c tool.Context, _ json.RawMessage) (json.RawMessage, error) {
			close(secondEntered)
			select {
			case <-secondRelease:
				return tool.Text("second result"), nil
			case <-c.Done():
				return nil, c.Err()
			}
		}}}}, sdk.SessionConfig{Messaging: broker, Delivery: sdk.DeliveryConfig{DisableIdleWakeup: true}})
	publishDelivery(t, sender, s, "before-start", messaging.Normal)
	task, err := sdk.StartTaskForTest(s, "start")
	if err != nil {
		t.Fatal(err)
	}
	awaitSignal(t, entered, "first blocked tool")
	awaitSignal(t, secondEntered, "second blocked tool")
	if _, err := s.DeliverPending(ctx); !errors.Is(err, sdk.ErrBusy) {
		t.Fatalf("manual delivery during task: %v", err)
	}
	publishDelivery(t, sender, s, "urgent-during-tool", messaging.Urgent)
	publishDelivery(t, sender, s, "normal-during-tool", messaging.Normal)
	unblock.Do(func() { close(release) })
	awaitSignal(t, firstFinished, "first tool completion")
	if calls.Load() != 1 {
		t.Fatal("model advanced before complete tool batch")
	}
	unblockSecond.Do(func() { close(secondRelease) })
	if _, err := task.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 3 || len(s.Tasks()) != 1 {
		t.Fatalf("calls=%d tasks=%d", calls.Load(), len(s.Tasks()))
	}
}

func TestIdleDeferralPreservesArrivalDuringCallback(t *testing.T) {
	ctx := deliveryContext(t)
	broker := lifecycleBroker(t)
	sender := deliverySender(t, broker)
	entered, release, inferred := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var unblock sync.Once
	defer unblock.Do(func() { close(release) })
	var decisions, calls atomic.Int32
	s := newDeliverySession(t, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		if calls.Add(1) != 1 {
			t.Error("deferral produced duplicate/empty task")
		} else {
			close(inferred)
		}
		text := historyText(r.Messages())
		if strings.Count(text, "first-arrival") != 1 || strings.Count(text, "second-arrival") != 1 {
			t.Errorf("lost/duplicate arrival: %+v", r.Messages())
		}
		return completion("done"), nil
	})}, Callbacks: sdk.AgentCallbacks{
		ShouldDeliver: func(c sdk.DeliveryContext) (bool, error) {
			if c.Reason == sdk.IdleWakeupDelivery && decisions.Add(1) == 1 {
				close(entered)
				select {
				case <-release:
					return false, nil
				case <-c.Done():
					return false, c.Err()
				}
			}
			return true, nil
		},
	}}, sdk.SessionConfig{Messaging: broker, Delivery: sdk.DeliveryConfig{}})
	publishDelivery(t, sender, s, "first-arrival", messaging.Normal)
	awaitSignal(t, entered, "first deferred generation")
	publishDelivery(t, sender, s, "second-arrival", messaging.Normal)
	unblock.Do(func() { close(release) })
	awaitSignal(t, inferred, "second generation reconsideration")
	if err := s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if decisions.Load() != 2 || calls.Load() != 1 || len(s.Tasks()) != 1 {
		t.Fatalf("decisions=%d calls=%d tasks=%d", decisions.Load(), calls.Load(), len(s.Tasks()))
	}
}

func TestShouldWakeSuppressesAdmissionButNotExplicitDelivery(t *testing.T) {
	ctx := deliveryContext(t)
	broker := lifecycleBroker(t)
	sender := deliverySender(t, broker)
	decided := make(chan struct{}, 1)
	var wakes atomic.Int32
	s := newDeliverySession(t, &sdk.Agent{Callbacks: sdk.AgentCallbacks{
		ShouldWake: func(c sdk.DeliveryContext) (bool, error) {
			wakes.Add(1)
			if c.Reason != sdk.IdleWakeupDelivery || c.TaskID != "" || len(c.Messages) == 0 {
				t.Errorf("wake context: %+v", c)
			}
			select {
			case decided <- struct{}{}:
			default:
			}
			return false, nil
		},
	}}, sdk.SessionConfig{Messaging: broker, Delivery: sdk.DeliveryConfig{}})
	publishDelivery(t, sender, s, "manual-only", messaging.Normal)
	awaitSignal(t, decided, "wake suppression")
	if err := s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if s.History().Len() != 0 || len(s.Tasks()) != 0 {
		t.Fatal("suppressed wake created work")
	}
	if n, err := s.DeliverPending(ctx); n != 1 || err != nil {
		t.Fatalf("explicit bypass: %d %v", n, err)
	}
	if wakes.Load() != 1 {
		t.Fatalf("explicit delivery called ShouldWake or idle suppression spun: %d", wakes.Load())
	}
}

func TestDeferredAgentDoesNotRetryForSiblingTaskWakeups(t *testing.T) {
	ctx := deliveryContext(t)
	broker := lifecycleBroker(t)
	sender := deliverySender(t, broker)
	decided := make(chan struct{}, 1)
	var decisions, recipientCalls atomic.Int32
	recipientDefinition := &sdk.Agent{Name: "recipient", Description: "holds pending input", Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) {
		recipientCalls.Add(1)
		return completion("ready"), nil
	})}}
	workerDefinition := &sdk.Agent{Name: "worker", Description: "runs independent tasks", Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) { return completion("work done"), nil })}}
	recipientDefinition.Callbacks.ShouldDeliver = func(c sdk.DeliveryContext) (bool, error) {
		if c.Agent.Name == "recipient" && c.Reason == sdk.IdleWakeupDelivery {
			decisions.Add(1)
			select {
			case decided <- struct{}{}:
			default:
			}
			return false, nil
		}
		return true, nil
	}
	s := newDeliverySession(t, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) { return completion("root ready"), nil })}, Subagents: []*sdk.Agent{recipientDefinition, workerDefinition}}, sdk.SessionConfig{Messaging: broker, Delivery: sdk.DeliveryConfig{}})
	recipient, recipientTask, err := sdk.SpawnForTest(s, "recipient", "start", sdk.SpawnOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := recipientTask.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	worker, workerTask, err := sdk.SpawnForTest(s, "worker", "start", sdk.SpawnOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := workerTask.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	publishDelivery(t, sender, recipient, "deferred-for-recipient", messaging.Normal)
	awaitSignal(t, decided, "recipient deferral")
	if err := s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"one", "two", "three"} {
		task, err := sdk.StartTaskForTest(worker, text)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := task.Wait(ctx); err != nil {
			t.Fatal(err)
		}
		if err := s.WaitIdle(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if decisions.Load() != 1 || recipientCalls.Load() != 1 {
		t.Fatalf("unrelated wakes reconsidered deferred input: decisions=%d calls=%d", decisions.Load(), recipientCalls.Load())
	}
}

func TestWakePolicyDoesNotBlockLocalSubmittedOperations(t *testing.T) {
	for _, disable := range []bool{false, true} {
		t.Run(fmt.Sprint(disable), func(t *testing.T) {
			ctx := deliveryContext(t)
			broker := lifecycleBroker(t)
			received := make(chan struct{}, 1)
			s := newDeliverySession(t, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
				if r.Messages().Len() != 1 || r.Messages().At(0).Text() != "local-work" {
					t.Errorf("submitted work request: %+v", r.Messages())
				}
				received <- struct{}{}
				return completion("done"), nil
			})}, Callbacks: sdk.AgentCallbacks{ShouldWake: func(sdk.DeliveryContext) (bool, error) { return false, nil }}}, sdk.SessionConfig{Messaging: broker, Delivery: sdk.DeliveryConfig{DisableIdleWakeup: disable}})
			text := "local-work"
			h, err := s.Submit(ctx, sdk.Operation{Message: &text})
			if err != nil {
				t.Fatal(err)
			}
			task, err := h.Wait(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := task.Wait(ctx); err != nil {
				t.Fatal(err)
			}
			awaitSignal(t, received, "submitted local work")
		})
	}
}

func TestIdleDeliveryHookErrorsAreObservableAndRetainBatch(t *testing.T) {
	for _, hook := range []string{"wake", "before", "format"} {
		t.Run(hook, func(t *testing.T) {
			ctx := deliveryContext(t)
			broker := lifecycleBroker(t)
			sender := deliverySender(t, broker)
			failure := errors.New("idle policy failed")
			observed := make(chan string, 1)
			callbacks := sdk.AgentCallbacks{}
			provider := traceEvents(t, []func(traceObservation){func(c traceObservation) {
				if c.Event.Kind == "scheduling_failed" {
					select {
					case observed <- c.Event.Attributes["outcome"]:
					default:
					}
				}
			}})
			switch hook {
			case "wake":
				callbacks.ShouldWake = func(sdk.DeliveryContext) (bool, error) { return false, failure }
			case "before":
				callbacks.ShouldDeliver = func(sdk.DeliveryContext) (bool, error) { return false, failure }
			case "format":
				callbacks.FormatDelivery = func(sdk.DeliveryContext) (string, error) { return "", failure }
			}
			s := newDeliverySession(t, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) {
				t.Error("failed idle policy issued inference")
				return completion("unexpected"), nil
			})}, Callbacks: callbacks}, sdk.SessionConfig{Messaging: broker, Delivery: sdk.DeliveryConfig{}}, provider)
			receipt := publishDelivery(t, sender, s, "retain-after-idle-error", messaging.Normal)
			select {
			case err := <-observed:
				if err != "error" {
					t.Fatalf("scheduling outcome: %v", err)
				}
			case <-ctx.Done():
				t.Fatal("idle failure was not observed")
			}
			if err := s.WaitIdle(ctx); err != nil {
				t.Fatal(err)
			}
			pending, err := s.PeekMessages(ctx, messaging.ReadOptions{MaxMessages: 1, MaxBytes: 1024})
			if err != nil || len(pending) != 1 || pending[0].ID != receipt.MessageID || len(s.Tasks()) != 0 || s.History().Len() != 0 {
				t.Fatalf("idle error lost batch/admitted task: %+v %v", pending, err)
			}
		})
	}
}

func TestShouldWakeReconsidersOnNewArrival(t *testing.T) {
	ctx := deliveryContext(t)
	broker := lifecycleBroker(t)
	sender := deliverySender(t, broker)
	firstDecision, inferred := make(chan struct{}), make(chan struct{})
	var wakes, calls atomic.Int32
	s := newDeliverySession(t, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		if calls.Add(1) == 1 {
			close(inferred)
		} else {
			t.Error("new arrival created extra task")
		}
		joined := historyText(r.Messages())
		if strings.Count(joined, "first-suppressed") != 1 || strings.Count(joined, "second-permitted") != 1 {
			t.Errorf("wake reconsideration lost/duplicated input: %+v", r.Messages())
		}
		return completion("done"), nil
	})}, Callbacks: sdk.AgentCallbacks{ShouldWake: func(c sdk.DeliveryContext) (bool, error) {
		if wakes.Add(1) == 1 {
			close(firstDecision)
			return false, nil
		}
		return sdk.DefaultShouldWake(c)
	}}}, sdk.SessionConfig{Messaging: broker, Delivery: sdk.DeliveryConfig{}})
	publishDelivery(t, sender, s, "first-suppressed", messaging.Normal)
	awaitSignal(t, firstDecision, "first wake decision")
	if err := s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if len(s.Tasks()) != 0 {
		t.Fatal("false ShouldWake admitted a task")
	}
	publishDelivery(t, sender, s, "second-permitted", messaging.Normal)
	awaitSignal(t, inferred, "permitted second wake")
	if err := s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if wakes.Load() != 2 || calls.Load() != 1 {
		t.Fatalf("wake decisions=%d calls=%d", wakes.Load(), calls.Load())
	}
}

func TestActiveDeliveryHookFailureRetainsPendingBatch(t *testing.T) {
	ctx := deliveryContext(t)
	broker := lifecycleBroker(t)
	sender := deliverySender(t, broker)
	failure := errors.New("active delivery rejected")
	s := newDeliverySession(t, &sdk.Agent{Callbacks: sdk.AgentCallbacks{ShouldDeliver: func(c sdk.DeliveryContext) (bool, error) {
		if c.TaskID == "" || c.Reason != sdk.TaskStartDelivery {
			t.Errorf("active boundary context: %+v", c)
		}
		return false, failure
	}}}, sdk.SessionConfig{Messaging: broker, Delivery: sdk.DeliveryConfig{DisableIdleWakeup: true}})
	receipt := publishDelivery(t, sender, s, "retain-active-failure", messaging.Normal)
	task, err := sdk.StartTaskForTest(s, "work")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := task.Wait(ctx); !errors.Is(err, failure) {
		t.Fatalf("active callback error identity: %v", err)
	}
	pending, err := s.PeekMessages(ctx, messaging.ReadOptions{MaxMessages: 1, MaxBytes: 1024})
	if err != nil || len(pending) != 1 || pending[0].ID != receipt.MessageID {
		t.Fatalf("active error drained batch: %+v %v", pending, err)
	}
	if again, err := sdk.StartTaskForTest(s, "retry"); again != nil || !errors.Is(err, sdk.ErrAgentFailed) {
		t.Fatalf("failed active agent restarted: %v %v", again, err)
	}
}

func TestIdleDeliverySurvivesCapacityFillingAfterSave(t *testing.T) {
	ctx := deliveryContext(t)
	broker := lifecycleBroker(t)
	sender := deliverySender(t, broker)
	policyEntered, policyRelease := make(chan struct{}), make(chan struct{})
	occupied, releaseOccupier := make(chan struct{}), make(chan struct{})
	committed, inferred := make(chan struct{}, 1), make(chan struct{}, 1)
	var unblockPolicy, unblockOccupier sync.Once
	defer unblockPolicy.Do(func() { close(policyRelease) })
	defer unblockOccupier.Do(func() { close(releaseOccupier) })
	var recipientCalls atomic.Int32
	recipientDefinition := &sdk.Agent{Name: "recipient", Description: "receives messages", Parameters: agentctx.AgentParameters{Model: modelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		if recipientCalls.Add(1) == 2 {
			if strings.Count(historyText(r.Messages()), "capacity-message") != 1 {
				t.Errorf("retained continuation duplicated input: %+v", r.Messages())
			}
			inferred <- struct{}{}
		}
		return completion("ready"), nil
	})}, Callbacks: sdk.AgentCallbacks{AfterDelivery: []sdk.AfterDeliveryCallback{func(c sdk.DeliveryResultContext) {
		if c.SavedMessages > 0 {
			select {
			case committed <- struct{}{}:
			default:
			}
		}
	}}}}

	occupierDefinition := &sdk.Agent{Name: "occupier", Description: "occupies subagent capacity", Parameters: agentctx.AgentParameters{Model: modelFunc(func(c context.Context, _ model.Request) (model.Response, error) {
		close(occupied)
		select {
		case <-releaseOccupier:
			return completion("released"), nil
		case <-c.Done():
			return model.Response{}, c.Err()
		}
	})}}
	recipientDefinition.Callbacks.ShouldDeliver = func(c sdk.DeliveryContext) (bool, error) {
		if c.Agent.Name == "recipient" && c.Reason == sdk.IdleWakeupDelivery {
			close(policyEntered)
			select {
			case <-policyRelease:
			case <-c.Done():
				return false, c.Err()
			}
		}
		return true, nil
	}
	s := newDeliverySession(t, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) { return completion("root ready"), nil })}, Subagents: []*sdk.Agent{recipientDefinition, occupierDefinition}}, sdk.SessionConfig{Messaging: broker, WorkLimits: sdk.WorkLimits{MaxSubagentTasks: 1}, Delivery: sdk.DeliveryConfig{}})
	recipient, task, err := sdk.SpawnForTest(s, "recipient", "start", sdk.SpawnOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := task.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	publishDelivery(t, sender, recipient, "capacity-message", messaging.Normal)
	awaitSignal(t, policyEntered, "idle policy reservation")
	_, occupierTask, err := sdk.SpawnForTest(s, "occupier", "occupy", sdk.SpawnOptions{})
	if err != nil {
		t.Fatal(err)
	}
	awaitSignal(t, occupied, "competing task capacity")
	unblockPolicy.Do(func() { close(policyRelease) })
	awaitSignal(t, committed, "history commit while capacity full")
	if recipientCalls.Load() != 1 {
		t.Fatal("idle task exceeded subagent capacity")
	}
	unblockOccupier.Do(func() { close(releaseOccupier) })
	if _, err := occupierTask.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	awaitSignal(t, inferred, "retained continuation after capacity release")
	if err := s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if recipientCalls.Load() != 2 || len(recipient.Tasks()) != 2 {
		t.Fatalf("continuation count: calls=%d tasks=%d", recipientCalls.Load(), len(recipient.Tasks()))
	}
}
