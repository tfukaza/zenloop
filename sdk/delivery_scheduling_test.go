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

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"

	"github.com/tfukaza/zenloop/sdk/internal/integration/testkit"
)

func TestDisabledIdleWakeupPreservesActiveUrgentAndNormalBoundaries(t *testing.T) {
	ctx := testkit.DeliveryContext(t)
	broker := testkit.LifecycleBroker(t)
	sender := testkit.DeliverySender(t, broker)
	entered, release := make(chan struct{}), make(chan struct{})
	secondEntered, secondRelease := make(chan struct{}), make(chan struct{})
	firstFinished := make(chan struct{})
	var unblockSecond sync.Once
	defer unblockSecond.Do(func() { close(secondRelease) })
	var unblock sync.Once
	defer unblock.Do(func() { close(release) })
	var calls atomic.Int32
	native := model.NewReplay("test", "test", "endpoint", []model.JSON{model.NewJSON([]byte(`{}`))})
	s := testkit.NewDeliverySession(t,
		&sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(_ context.Context, request model.Request) (model.Response, error) {
			n := calls.Add(1)
			switch n {
			case 1:
				joined := testkit.HistoryText(request.Messages())
				if !strings.Contains(joined, "before-start") {
					t.Error("explicit start did not receive idle pending input")
				}
				response := testkit.Batch(testkit.Call("work-1", "work"), testkit.Call("work-2", "second"))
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
				if strings.Contains(testkit.HistoryText(request.Messages()), "normal-during-tool") {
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
			return testkit.Completion("done"), nil
		})}, Tools: []tool.Tool{tooltest.Fixture{Spec: testkit.Spec("work"), Fn: func(c tool.Context, _ json.RawMessage) (json.RawMessage, error) {
			close(entered)
			select {
			case <-release:
				close(firstFinished)
				return tool.Text("result"), nil
			case <-c.Done():
				return nil, c.Err()
			}
		}}, tooltest.Fixture{Spec: testkit.Spec("second"), Fn: func(c tool.Context, _ json.RawMessage) (json.RawMessage, error) {
			close(secondEntered)
			select {
			case <-secondRelease:
				return tool.Text("second result"), nil
			case <-c.Done():
				return nil, c.Err()
			}
		}}}}, sdk.SessionConfig{Messaging: broker, WorkQueue: sdk.WorkQueueConfig{DisableIdleWakeup: true}})
	testkit.PublishDelivery(t, sender, s, "before-start", messaging.Normal)
	task, err := startTask(s, "start")
	if err != nil {
		t.Fatal(err)
	}
	testkit.AwaitSignal(t, entered, "first blocked tool")
	testkit.AwaitSignal(t, secondEntered, "second blocked tool")
	if _, err := s.DeliverPending(ctx); !errors.Is(err, sdk.ErrBusy) {
		t.Fatalf("manual delivery during task: %v", err)
	}
	testkit.PublishDelivery(t, sender, s, "urgent-during-tool", messaging.Urgent)
	testkit.PublishDelivery(t, sender, s, "normal-during-tool", messaging.Normal)
	unblock.Do(func() { close(release) })
	testkit.AwaitSignal(t, firstFinished, "first tool completion")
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
	if calls.Load() != 3 || len(sdk.RunSlotForTest(s)) != 1 {
		t.Fatalf("calls=%d tasks=%d", calls.Load(), len(sdk.RunSlotForTest(s)))
	}
}

func TestIdleDeferralPreservesArrivalDuringCallback(t *testing.T) {
	ctx := testkit.DeliveryContext(t)
	broker := testkit.LifecycleBroker(t)
	sender := testkit.DeliverySender(t, broker)
	entered, release, inferred := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var unblock sync.Once
	defer unblock.Do(func() { close(release) })
	var decisions, calls atomic.Int32
	s := testkit.NewDeliverySession(t, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		if calls.Add(1) != 1 {
			t.Error("deferral produced duplicate/empty task")
		} else {
			close(inferred)
		}
		text := testkit.HistoryText(r.Messages())
		if strings.Count(text, "first-arrival") != 1 || strings.Count(text, "second-arrival") != 1 {
			t.Errorf("lost/duplicate arrival: %+v", r.Messages())
		}
		return testkit.Completion("done"), nil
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
	}}, sdk.SessionConfig{Messaging: broker, WorkQueue: sdk.WorkQueueConfig{}})
	testkit.PublishDelivery(t, sender, s, "first-arrival", messaging.Normal)
	testkit.AwaitSignal(t, entered, "first deferred generation")
	testkit.PublishDelivery(t, sender, s, "second-arrival", messaging.Normal)
	unblock.Do(func() { close(release) })
	testkit.AwaitSignal(t, inferred, "second generation reconsideration")
	if err := s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if decisions.Load() != 2 || calls.Load() != 1 || len(sdk.RunSlotForTest(s)) != 1 {
		t.Fatalf("decisions=%d calls=%d tasks=%d", decisions.Load(), calls.Load(), len(sdk.RunSlotForTest(s)))
	}
}

func TestShouldWakeSuppressesAdmissionButNotExplicitDelivery(t *testing.T) {
	ctx := testkit.DeliveryContext(t)
	broker := testkit.LifecycleBroker(t)
	sender := testkit.DeliverySender(t, broker)
	decided := make(chan struct{}, 1)
	var wakes atomic.Int32
	s := testkit.NewDeliverySession(t, &sdk.Agent{Callbacks: sdk.AgentCallbacks{
		ShouldWake: func(c sdk.DeliveryContext) (bool, error) {
			wakes.Add(1)
			if c.Reason != sdk.IdleWakeupDelivery || len(c.Messages) == 0 {
				t.Errorf("wake context: %+v", c)
			}
			select {
			case decided <- struct{}{}:
			default:
			}
			return false, nil
		},
	}}, sdk.SessionConfig{Messaging: broker, WorkQueue: sdk.WorkQueueConfig{}})
	testkit.PublishDelivery(t, sender, s, "manual-only", messaging.Normal)
	testkit.AwaitSignal(t, decided, "wake suppression")
	if err := s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if s.History().Len() != 0 || len(sdk.RunSlotForTest(s)) != 0 {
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
	ctx := testkit.DeliveryContext(t)
	broker := testkit.LifecycleBroker(t)
	sender := testkit.DeliverySender(t, broker)
	decided := make(chan struct{}, 1)
	var decisions, recipientCalls atomic.Int32
	recipientDefinition := &sdk.Agent{Name: "recipient", Description: "holds pending input", Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) {
		recipientCalls.Add(1)
		return testkit.Completion("ready"), nil
	})}}
	workerDefinition := &sdk.Agent{Name: "worker", Description: "runs independent tasks", Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) {
		return testkit.Completion("work done"), nil
	})}}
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
	s := testkit.NewDeliverySession(t, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) {
		return testkit.Completion("root ready"), nil
	})}, Subagents: []*sdk.Agent{recipientDefinition, workerDefinition}}, sdk.SessionConfig{Messaging: broker, WorkQueue: sdk.WorkQueueConfig{}})
	recipient, recipientTask := assignChild(t, s, "recipient", "start")
	if _, err := recipientTask.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	worker, workerTask := assignChild(t, s, "worker", "start")
	if _, err := workerTask.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	testkit.PublishDelivery(t, sender, recipient, "deferred-for-recipient", messaging.Normal)
	testkit.AwaitSignal(t, decided, "recipient deferral")
	if err := s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"one", "two", "three"} {
		task, err := startTask(worker, text)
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
			ctx := testkit.DeliveryContext(t)
			broker := testkit.LifecycleBroker(t)
			received := make(chan struct{}, 1)
			s := testkit.NewDeliverySession(t, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
				if r.Messages().Len() != 1 || r.Messages().At(0).Text() != "local-work" {
					t.Errorf("submitted work request: %+v", r.Messages())
				}
				received <- struct{}{}
				return testkit.Completion("done"), nil
			})}, Callbacks: sdk.AgentCallbacks{ShouldWake: func(sdk.DeliveryContext) (bool, error) { return false, nil }}}, sdk.SessionConfig{Messaging: broker, WorkQueue: sdk.WorkQueueConfig{DisableIdleWakeup: disable}})
			text := "local-work"
			h, err := s.Submit(ctx, sdk.Operation{Input: &sdk.UserMessage{Text: text}})
			if err != nil {
				t.Fatal(err)
			}
			taskErr := h.Wait(ctx)
			task := s.CurrentRunForTest()
			err = taskErr
			if err != nil {
				t.Fatal(err)
			}
			if _, err := task.Wait(ctx); err != nil {
				t.Fatal(err)
			}
			testkit.AwaitSignal(t, received, "submitted local work")
		})
	}
}

func TestIdleDeliveryHookErrorsAreObservableAndRetainBatch(t *testing.T) {
	for _, hook := range []string{"wake", "before", "format"} {
		t.Run(hook, func(t *testing.T) {
			ctx := testkit.DeliveryContext(t)
			broker := testkit.LifecycleBroker(t)
			sender := testkit.DeliverySender(t, broker)
			failure := errors.New("idle policy failed")
			observed := make(chan string, 1)
			callbacks := sdk.AgentCallbacks{}
			provider := testkit.TraceEvents(t, []func(testkit.TraceObservation){func(c testkit.TraceObservation) {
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
			s := testkit.NewDeliverySession(t, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) {
				t.Error("failed idle policy issued inference")
				return testkit.Completion("unexpected"), nil
			})}, Callbacks: callbacks}, sdk.SessionConfig{Messaging: broker, WorkQueue: sdk.WorkQueueConfig{}}, provider)
			receipt := testkit.PublishDelivery(t, sender, s, "retain-after-idle-error", messaging.Normal)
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
			if err != nil || len(pending) != 1 || pending[0].ID != receipt.MessageID || len(sdk.RunSlotForTest(s)) != 0 || s.History().Len() != 0 {
				t.Fatalf("idle error lost batch/admitted task: %+v %v", pending, err)
			}
		})
	}
}

func TestShouldWakeReconsidersOnNewArrival(t *testing.T) {
	ctx := testkit.DeliveryContext(t)
	broker := testkit.LifecycleBroker(t)
	sender := testkit.DeliverySender(t, broker)
	firstDecision, inferred := make(chan struct{}), make(chan struct{})
	var wakes, calls atomic.Int32
	s := testkit.NewDeliverySession(t, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		if calls.Add(1) == 1 {
			close(inferred)
		} else {
			t.Error("new arrival created extra task")
		}
		joined := testkit.HistoryText(r.Messages())
		if strings.Count(joined, "first-suppressed") != 1 || strings.Count(joined, "second-permitted") != 1 {
			t.Errorf("wake reconsideration lost/duplicated input: %+v", r.Messages())
		}
		return testkit.Completion("done"), nil
	})}, Callbacks: sdk.AgentCallbacks{ShouldWake: func(c sdk.DeliveryContext) (bool, error) {
		if wakes.Add(1) == 1 {
			close(firstDecision)
			return false, nil
		}
		return sdk.DefaultShouldWake(c)
	}}}, sdk.SessionConfig{Messaging: broker, WorkQueue: sdk.WorkQueueConfig{}})
	testkit.PublishDelivery(t, sender, s, "first-suppressed", messaging.Normal)
	testkit.AwaitSignal(t, firstDecision, "first wake decision")
	if err := s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if len(sdk.RunSlotForTest(s)) != 0 {
		t.Fatal("false ShouldWake admitted a task")
	}
	testkit.PublishDelivery(t, sender, s, "second-permitted", messaging.Normal)
	testkit.AwaitSignal(t, inferred, "permitted second wake")
	if err := s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if wakes.Load() != 2 || calls.Load() != 1 {
		t.Fatalf("wake decisions=%d calls=%d", wakes.Load(), calls.Load())
	}
}

func TestActiveDeliveryHookFailureRetainsPendingBatch(t *testing.T) {
	ctx := testkit.DeliveryContext(t)
	broker := testkit.LifecycleBroker(t)
	sender := testkit.DeliverySender(t, broker)
	failure := errors.New("active delivery rejected")
	s := testkit.NewDeliverySession(t, &sdk.Agent{Callbacks: sdk.AgentCallbacks{ShouldDeliver: func(c sdk.DeliveryContext) (bool, error) {
		if c.Reason != sdk.RunStartDelivery {
			t.Errorf("active boundary context: %+v", c)
		}
		return false, failure
	}}}, sdk.SessionConfig{Messaging: broker, WorkQueue: sdk.WorkQueueConfig{DisableIdleWakeup: true}})
	receipt := testkit.PublishDelivery(t, sender, s, "retain-active-failure", messaging.Normal)
	task, err := startTask(s, "work")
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
	if again, err := startTask(s, "retry"); again != nil || !errors.Is(err, sdk.ErrAgentFailed) {
		t.Fatalf("failed active agent restarted: %v %v", again, err)
	}
}

func TestIdleDeliveryRunsWithFullSubagentTree(t *testing.T) {
	ctx := testkit.DeliveryContext(t)
	broker := testkit.LifecycleBroker(t)
	sender := testkit.DeliverySender(t, broker)
	policyEntered, policyRelease := make(chan struct{}), make(chan struct{})
	occupied, releaseOccupier := make(chan struct{}), make(chan struct{})
	committed, inferred := make(chan struct{}, 1), make(chan struct{}, 1)
	var unblockPolicy, unblockOccupier sync.Once
	defer unblockPolicy.Do(func() { close(policyRelease) })
	defer unblockOccupier.Do(func() { close(releaseOccupier) })
	var recipientCalls atomic.Int32
	prompt := "updated during idle delivery"
	recipientDefinition := &sdk.Agent{Name: "recipient", Description: "receives messages", Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		if recipientCalls.Add(1) == 2 {
			if !strings.Contains(r.SystemPrompt(), prompt) {
				t.Error("scheduled reply missed the configuration update")
			}
			if strings.Count(testkit.HistoryText(r.Messages()), "capacity-message") != 1 {
				t.Errorf("scheduled reply duplicated input: %+v", r.Messages())
			}
			inferred <- struct{}{}
		}
		return testkit.Completion("ready"), nil
	})}, Callbacks: sdk.AgentCallbacks{AfterDelivery: []sdk.AfterDeliveryCallback{func(c sdk.DeliveryResultContext) {
		if c.SavedMessages > 0 {
			select {
			case committed <- struct{}{}:
			default:
			}
		}
	}}}}

	occupierDefinition := &sdk.Agent{Name: "occupier", Description: "occupies subagent capacity", Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(c context.Context, _ model.Request) (model.Response, error) {
		close(occupied)
		select {
		case <-releaseOccupier:
			return testkit.Completion("released"), nil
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
	s := testkit.NewDeliverySession(t, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) {
		return testkit.Completion("root ready"), nil
	})}, Subagents: []*sdk.Agent{recipientDefinition, occupierDefinition}}, sdk.SessionConfig{Messaging: broker, WorkLimits: sdk.WorkLimits{MaxSubagents: 2}, WorkQueue: sdk.WorkQueueConfig{}})
	recipient, task := assignChild(t, s, "recipient", "start")
	if _, err := task.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	testkit.PublishDelivery(t, sender, recipient, "capacity-message", messaging.Normal)
	testkit.AwaitSignal(t, policyEntered, "idle policy reservation")
	_, occupierTask := assignChild(t, s, "occupier", "occupy")
	testkit.AwaitSignal(t, occupied, "other subagent running")
	update, err := recipient.Update(ctx, sdk.AgentUpdate{Parameters: sdk.AgentParametersUpdate{SystemPrompt: &prompt}})
	if err != nil {
		t.Fatal(err)
	}
	unblockPolicy.Do(func() { close(policyRelease) })
	testkit.AwaitSignal(t, committed, "history commit while capacity full")
	testkit.AwaitSignal(t, inferred, "recipient ran while the subagent tree was full")
	if err := update.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	unblockOccupier.Do(func() { close(releaseOccupier) })
	if _, err := occupierTask.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if recipientCalls.Load() != 2 || len(sdk.RunSlotForTest(recipient)) != 1 {
		t.Fatalf("scheduled reply: calls=%d tasks=%d", recipientCalls.Load(), len(sdk.RunSlotForTest(recipient)))
	}
}

func TestIdleDeliveryDoesNotBlockOtherAgents(t *testing.T) {
	ctx := testkit.DeliveryContext(t)
	broker := testkit.LifecycleBroker(t)
	sender := testkit.DeliverySender(t, broker)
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
	worker := &sdk.Agent{Name: "worker", Description: "independent worker", Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		if strings.Contains(testkit.HistoryText(r.Messages()), "independent-delivery") {
			select {
			case progressed <- struct{}{}:
			default:
			}
		}
		return testkit.Completion("done"), nil
	})}}
	var slowCalls atomic.Int32
	slowDefinition := &sdk.Agent{Name: "slow", Description: "defers inbox work", Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) {
		slowCalls.Add(1)
		return testkit.Completion("slow ready"), nil
	})}, Callbacks: sdk.AgentCallbacks{ShouldWake: wake}}
	root := &sdk.Agent{Name: "lead", Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) {
		return testkit.Completion("root ready"), nil
	})}, Subagents: []*sdk.Agent{slowDefinition, worker}}
	s := testkit.NewDeliverySession(t, root, sdk.SessionConfig{Messaging: broker})
	slow, initialSlow := assignChild(t, s, "slow", "ready")
	if _, err := initialSlow.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	child, task := assignChild(t, s, "worker", "ready")
	if _, err := task.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	first := testkit.PublishDelivery(t, sender, slow, "blocked-batch", messaging.Normal)
	testkit.AwaitSignal(t, entered, "slow wake callback")
	second := testkit.PublishDelivery(t, sender, slow, "another-arrival", messaging.Normal)
	testkit.PublishDelivery(t, sender, child, "independent-delivery", messaging.Normal)
	select {
	case <-progressed:
	case <-ctx.Done():
		t.Fatal("blocked sibling callback prevented independent child progress")
	}
	if maxActive.Load() != 1 {
		t.Fatalf("overlapping callbacks for same agent: %d", maxActive.Load())
	}
	unblock.Do(func() { close(release) })
	testkit.AwaitSignal(t, reconsidered, "new arrival reconsidered after reservation")
	if err := s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if maxActive.Load() != 1 || decisions.Load() != 2 {
		t.Fatalf("reservation handling max=%d decisions=%d", maxActive.Load(), decisions.Load())
	}
	if slowCalls.Load() != 1 || len(sdk.RunSlotForTest(slow)) != 1 {
		t.Fatalf("deferred sibling started unexpected work: calls=%d tasks=%d", slowCalls.Load(), len(sdk.RunSlotForTest(slow)))
	}
	pending, err := slow.PeekMessages(ctx, messaging.ReadOptions{MaxMessages: 2, MaxBytes: 1024})
	if err != nil || len(pending) != 2 || pending[0].ID != first.MessageID || pending[1].ID != second.MessageID {
		t.Fatalf("deferred sibling lost pending messages: %+v %v", pending, err)
	}
}

func TestIdleDeliveryReservationRechecksNewBackgroundCompletion(t *testing.T) {
	ctx := testkit.DeliveryContext(t)
	broker := testkit.LifecycleBroker(t)
	sender := testkit.DeliverySender(t, broker)
	wakeEntered, wakeRelease := make(chan struct{}), make(chan struct{})
	aEntered, aRelease := make(chan struct{}), make(chan struct{})
	bProgress, bRelease := make(chan struct{}), make(chan struct{})
	rootResumed := make(chan struct{}, 1)
	var wakeOnce, aOnce, bOnce sync.Once
	defer wakeOnce.Do(func() { close(wakeRelease) })
	defer aOnce.Do(func() { close(aRelease) })
	defer bOnce.Do(func() { close(bRelease) })
	const marker = "unique-child-a-completion"
	childA := &sdk.Agent{Name: "a", Description: "completes while root is reserved", Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(c context.Context, _ model.Request) (model.Response, error) {
		close(aEntered)
		select {
		case <-aRelease:
			return testkit.Completion(marker), nil
		case <-c.Done():
			return model.Response{}, c.Err()
		}
	})}}
	var bCalls atomic.Int32
	childB := &sdk.Agent{Name: "b", Description: "proves scheduler progress", Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(c context.Context, request model.Request) (model.Response, error) {
		switch bCalls.Add(1) {
		case 1:
			return testkit.Completion("b ready"), nil
		case 2:
			if request.Messages().At(request.Messages().Len()-1).Text() != "independent scheduler work" {
				t.Errorf("sibling request lost submitted work: %+v", request.Messages())
			}
			close(bProgress)
			select {
			case <-bRelease:
				return testkit.Completion("b finished"), nil
			case <-c.Done():
				return model.Response{}, c.Err()
			}
		default:
			return model.Response{}, errors.New("unexpected sibling request")
		}
	})}}
	s := testkit.NewDeliverySession(t, &sdk.Agent{
		Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(_ context.Context, request model.Request) (model.Response, error) {
			text := testkit.HistoryText(request.Messages())
			if strings.Contains(text, marker) {
				if strings.Count(text, marker) != 1 {
					t.Errorf("background completion duplicated in root request: %+v", request.Messages())
				}
				select {
				case rootResumed <- struct{}{}:
				default:
				}
			}
			return testkit.Completion("root ready"), nil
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
	// The root has started, so its children's ended tasks are reported to it.
	ready, err := startTask(s, "ready")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ready.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	b, initial := assignChild(t, s, "b", "ready")
	if _, err := initial.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	_, completing := assignChild(t, s, "a", "complete later")
	testkit.AwaitSignal(t, aEntered, "child a blocked model")
	testkit.PublishDelivery(t, sender, s, "deferred inbox input", messaging.Normal)
	testkit.AwaitSignal(t, wakeEntered, "root wake callback")
	aOnce.Do(func() { close(aRelease) })
	if _, err := completing.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	message := "independent scheduler work"
	handle, err := b.Submit(ctx, sdk.Operation{Input: &sdk.UserMessage{Text: message}})
	if err != nil {
		t.Fatal(err)
	}
	testkit.AwaitSignal(t, bProgress, "scheduler passed reserved root")
	wakeOnce.Do(func() { close(wakeRelease) })
	testkit.AwaitSignal(t, rootResumed, "root reconsidered child completion after reservation")
	bOnce.Do(func() { close(bRelease) })
	bTaskErr := handle.Wait(ctx)
	bTask := b.CurrentRunForTest()
	err = bTaskErr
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
