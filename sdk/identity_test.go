package sdk_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/tfukaza/zenloop/sdk/tool/tooltest"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/work"

	"github.com/tfukaza/zenloop/sdk/internal/integration/testkit"
)

func readableIdentity(id, prefix string) bool {
	return regexp.MustCompile(`^` + regexp.QuoteMeta(prefix) + `-[a-z]+-[a-z]+-[a-z]+-[1-9][0-9]*$`).MatchString(id)
}

func TestAgentIdentityAndContinuationAreRetained(t *testing.T) {
	ctx := testkit.DeliveryContext(t)
	var id string
	requests, reviews := 0, 0
	s := testkit.MustSession(t, sdk.Agent{Name: "reviewer", Parameters: agentctx.AgentParameters{SystemPromptSections: []string{"identity"}, Model: testkit.ModelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		requests++
		if !testkit.RuntimeTextIn(r, id) || strings.Contains(r.SystemPrompt(), id) {
			t.Errorf("identity projection is incorrect: %s", r.SystemPrompt())
		}
		if testkit.RuntimeTextIn(r, "Check the result once more.") != (requests == 2) {
			t.Errorf("continuation projection is incorrect on request %d", requests)
		}
		if requests > 2 {
			return model.Response{}, errors.New("unexpected extra generation")
		}
		return testkit.Completion("candidate"), nil
	})}, Callbacks: sdk.AgentCallbacks{ReviewTaskResult: func(sdk.TaskReviewContext) (sdk.TaskReviewDecision, error) {
		reviews++
		return sdk.TaskReviewDecision{Continue: reviews == 1, Feedback: "Check the result once more."}, nil
	}}})
	id = s.ID()
	task, err := startTask(s, "review")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := task.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if requests != 2 || reviews != 2 {
		t.Fatalf("requests=%d reviews=%d", requests, reviews)
	}
}

func TestReadableAgentIdentitySurvivesUpdatesAndFollowup(t *testing.T) {
	ctx := testkit.DeliveryContext(t)
	var id string
	var requests atomic.Int32
	s := testkit.MustSession(t, sdk.Agent{
		Name: "reviewer/../../<unsafe>",
		Parameters: agentctx.AgentParameters{SystemPromptSections: []string{"identity"}, Model: testkit.ModelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
			requests.Add(1)
			if !testkit.RuntimeTextIn(r, id) || strings.Contains(r.SystemPrompt(), id) {
				t.Errorf("identity missing from retained context: %s", r.SystemPrompt())
			}
			return testkit.Completion("done"), nil
		})},
		Callbacks: sdk.AgentCallbacks{
			SystemPrompt: func(sdk.PromptContext) (string, error) { return "custom guidance", nil },
		},
	})
	id = s.ID()
	if !regexp.MustCompile(`^[A-Za-z0-9_-]+-[a-z]+-[a-z]+-[a-z]+-[1-9][0-9]*$`).MatchString(id) {
		t.Fatalf("unsafe or unreadable agent identity %q", id)
	}
	for _, text := range []string{"first task", "follow-up"} {
		task, err := startTask(s, text)
		if err != nil {
			t.Fatal(err)
		}
		if !readableIdentity(task.ID(), "task") {
			t.Errorf("unreadable task identity %q", task.ID())
		}
		if _, err := task.Wait(ctx); err != nil {
			t.Fatal(err)
		}
		if text == "first task" {
			name := "renamed"
			if err := waitUpdate(s, ctx, sdk.AgentUpdate{Name: &name}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if s.ID() != id || s.Name() != "renamed" || requests.Load() != 2 {
		t.Fatalf("id=%q name=%q requests=%d", s.ID(), s.Name(), requests.Load())
	}
}

func TestReadableSiblingIdentitiesAndParentReferences(t *testing.T) {
	ctx := testkit.DeliveryContext(t)
	observed := make(chan string, 2)
	child := &sdk.Agent{Name: "reviewer", Description: "Reviews code", Parameters: agentctx.AgentParameters{SystemPromptSections: []string{"identity"}, Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) {
		return testkit.Completion("reviewed"), nil
	})}, Callbacks: sdk.AgentCallbacks{BeforeModel: []sdk.BeforeModelCallback{func(c sdk.ModelRequestContext) error {
		if !testkit.RuntimeTextIn(c.Request.Request(), "This agent ID: "+c.Agent.ID) {
			t.Error("child prompt does not identify its own instance")
		}
		observed <- c.Agent.ID
		return nil
	}}}}
	s := testkit.MustSession(t, sdk.Agent{Name: "root", Subagents: []*sdk.Agent{child}, Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) {
		return testkit.Completion("acknowledged"), nil
	})}})
	seen := map[string]bool{s.ID(): true}
	for range 2 {
		agent, task := assignChild(t, s, "reviewer", "review")
		if _, err := task.Wait(ctx); err != nil {
			t.Fatal(err)
		}
		if !readableIdentity(agent.ID(), "reviewer") || seen[agent.ID()] || agent.Snapshot().ParentID != s.ID() {
			t.Fatalf("invalid child identity: %+v", agent.Snapshot())
		}
		seen[agent.ID()] = true
		if got := <-observed; got != agent.ID() {
			t.Fatalf("child callback identity %q, want %q", got, agent.ID())
		}
		if err := s.WaitIdle(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

func TestReadableToolIdentitiesPreserveNativeCorrelation(t *testing.T) {
	ctx := testkit.DeliveryContext(t)
	var modelIDs, beforeIDs, executedIDs, afterIDs []string
	step := 0
	s := testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		step++
		if step > 1 {
			calls := r.Messages().At(r.Messages().Len() - 2).ToolCalls()
			results := r.Messages().At(r.Messages().Len() - 1).ToolResults()
			if calls.Len() != 1 || results.Len() != 1 {
				return model.Response{}, errors.New("missing tool exchange")
			}
			c, result := calls.At(0), results.At(0)
			if c.ProviderID() != "native-1" || c.ID() != result.CallID() || !readableIdentity(c.ID(), "read_file") {
				t.Errorf("tool correlation: call=%+v result=%+v", c, result)
			}
			var envelope struct {
				CallID string `json:"call_id"`
			}
			if err := json.Unmarshal([]byte(result.Envelope()), &envelope); err != nil || envelope.CallID != c.ID() {
				t.Errorf("tool envelope lacks public identity: %s (%v)", result.Envelope(), err)
			}
		}
		if step <= 2 {
			return testkit.Batch(testkit.Call("native-1", "read_file")), nil
		}
		if step != 3 {
			return model.Response{}, errors.New("unexpected extra generation")
		}
		return testkit.Completion("done"), nil
	})}, Tools: []tool.Tool{tooltest.Fixture{Spec: testkit.Spec("read_file"), Fn: func(c tool.Context, _ json.RawMessage) (json.RawMessage, error) {
		executedIDs = append(executedIDs, c.CallID)
		return tool.Text("contents"), nil
	}}}, Callbacks: sdk.AgentCallbacks{
		AfterModel: []sdk.AfterModelCallback{func(c sdk.ModelResultContext) {
			for _, call := range c.Response.Message.ToolCalls().All() {
				modelIDs = append(modelIDs, call.ID())
				if call.ProviderID() != "native-1" {
					t.Errorf("native correlation lost before AfterModel: %+v", call)
				}
			}
		}},
		BeforeTool: []tool.BeforeCallCallback{func(c tool.CallContext) error { beforeIDs = append(beforeIDs, c.CallID); return nil }},
		AfterTool:  []tool.AfterCallCallback{func(c tool.CallResultContext) { afterIDs = append(afterIDs, c.CallID) }},
	}})
	task, err := startTask(s, "read twice")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := task.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if len(modelIDs) != 2 || modelIDs[0] == modelIDs[1] || !slices.Equal(modelIDs, beforeIDs) || !slices.Equal(modelIDs, executedIDs) || !slices.Equal(modelIDs, afterIDs) {
		t.Fatalf("identity mismatch: model=%v before=%v execution=%v after=%v", modelIDs, beforeIDs, executedIDs, afterIDs)
	}
}

func TestReadableBackgroundInvocationHasOneIdentity(t *testing.T) {
	for _, source := range []string{"model", "direct"} {
		t.Run(source, func(t *testing.T) {
			ctx := testkit.DeliveryContext(t)
			entered := make(chan string, 1)
			release := make(chan struct{})
			var invocationID string
			var calls atomic.Int32
			wrapped, err := tool.WithExecution(tooltest.Fixture{Spec: testkit.Spec("slow"), Fn: func(c tool.Context, _ json.RawMessage) (json.RawMessage, error) {
				entered <- c.CallID
				select {
				case <-release:
					return tool.Text("result"), nil
				case <-c.Done():
					return nil, c.Err()
				}
			}}, tool.ExecutionOptions{Mode: tool.ModelChoice})
			if err != nil {
				t.Fatal(err)
			}
			s := testkit.MustSession(t, sdk.Agent{Tools: []tool.Tool{wrapped}, Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
				n := calls.Add(1)
				if source == "model" && n == 1 {
					return testkit.Batch(model.NewToolCall(model.ToolCallInput{ID: "native-bg", Name: "slow", Arguments: json.RawMessage(`{"background":true}`)})), nil
				}
				if source == "model" && n == 2 {
					result := r.Messages().At(2).ToolResults().At(0)
					if result.HasWork() == false || result.CallID() != result.Work().ID {
						t.Errorf("launch introduced a second identity: %+v", result)
					}
					return testkit.Completion("launched"), nil
				}
				found := false
				for _, msg := range r.Messages().All() {
					found = found || strings.Contains(msg.Text(), `<background-result id="`+invocationID+`"`)
				}
				if !found {
					t.Errorf("completion lost invocation identity %q", invocationID)
				}
				return testkit.Completion("acknowledged"), nil
			})}, Callbacks: sdk.AgentCallbacks{BeforeTool: []tool.BeforeCallCallback{func(c tool.CallContext) error {
				if c.CallID != c.WorkID {
					t.Errorf("callback call=%q work=%q", c.CallID, c.WorkID)
				}
				return nil
			}}}})
			var handle *sdk.ToolRun
			if source == "model" {
				task, err := startTask(s, "launch")
				if err != nil {
					t.Fatal(err)
				}
				if _, err := task.Wait(ctx); err != nil {
					t.Fatal(err)
				}
			} else {
				handle, err = s.StartTool("slow", json.RawMessage(`{}`))
				if err != nil {
					t.Fatal(err)
				}
			}
			select {
			case invocationID = <-entered:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if !readableIdentity(invocationID, "slow") {
				t.Fatalf("unreadable invocation %q", invocationID)
			}
			items := s.Background()
			if len(items) != 1 || items[0].ID != invocationID || handle != nil && handle.ID() != invocationID {
				t.Fatalf("background handle identity differs: %+v", items)
			}
			close(release)
			if err := s.WaitIdle(ctx); err != nil {
				t.Fatal(err)
			}
			wantCalls := int32(1)
			if source == "model" {
				wantCalls = 3
			}
			if calls.Load() != wantCalls {
				t.Fatalf("model calls=%d, want %d", calls.Load(), wantCalls)
			}
		})
	}
}

type failingIdentityBroker struct {
	messaging.Broker
	fail atomic.Bool
	err  error
}

func (b *failingIdentityBroker) ReserveIDs(ctx context.Context, count int) ([]string, error) {
	if b.fail.Load() {
		return nil, b.err
	}
	return b.Broker.ReserveIDs(ctx, count)
}

func TestIdentityAllocationFailureDoesNotAdmitTask(t *testing.T) {
	for _, source := range []string{"direct", "queued"} {
		t.Run(source, func(t *testing.T) {
			ctx := testkit.DeliveryContext(t)
			want := errors.New("identity authority unavailable")
			broker := &failingIdentityBroker{Broker: testkit.LifecycleBroker(t), err: want}
			failed := make(chan string, 1)
			var failures atomic.Int32
			s := testkit.NewDeliverySession(t, &sdk.Agent{Callbacks: sdk.AgentCallbacks{}}, sdk.SessionConfig{Messaging: broker}, testkit.TraceEvents(t, []func(testkit.TraceObservation){func(c testkit.TraceObservation) {
				if c.Event.Kind == "scheduling_failed" {
					failures.Add(1)
					select {
					case failed <- c.Event.Attributes["outcome"]:
					default:
					}
				}
			}}))
			broker.fail.Store(true)
			for i := 0; ; i++ {
				_, err := s.NewID(ctx, "probe")
				if errors.Is(err, want) {
					break
				}
				if err != nil || i >= 32 {
					t.Fatalf("expected exhausted allocator, attempt=%d err=%v", i, err)
				}
			}
			message := "must not be admitted"
			if source == "direct" {
				if task, err := startTask(s, message); task != nil || !errors.Is(err, want) {
					t.Fatalf("task=%v err=%v", task, err)
				}
			} else {
				handle, err := s.Submit(ctx, sdk.Operation{Input: &sdk.UserMessage{Text: message}})
				if err != nil {
					t.Fatal(err)
				}
				if err := handle.Wait(ctx); !errors.Is(err, want) {
					t.Fatalf("queued err=%v", err)
				}
				select {
				case err := <-failed:
					if err != "error" {
						t.Fatalf("scheduling failure outcome: %v", err)
					}
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
				if s.Snapshot().State != sdk.AgentFailed {
					t.Fatalf("agent was not fenced: %+v", s.Snapshot())
				}
				if _, err := s.Submit(ctx, sdk.Operation{Input: &sdk.UserMessage{Text: message}}); !errors.Is(err, sdk.ErrAgentFailed) {
					t.Fatalf("failed agent accepted another operation: %v", err)
				}
			}
			if len(sdk.RunSlotForTest(s)) != 0 || s.History().Len() != 0 {
				t.Fatalf("failed allocation admitted work: tasks=%d history=%d", len(sdk.RunSlotForTest(s)), s.History().Len())
			}
			if err := s.WaitIdle(ctx); err != nil {
				t.Fatal(err)
			}
			if err := s.Close(ctx); err != nil {
				t.Fatal(err)
			}
			wantFailures := int32(0)
			if source == "queued" {
				wantFailures = 1
			}
			if failures.Load() != wantFailures {
				t.Fatalf("scheduling failures=%d, want %d", failures.Load(), wantFailures)
			}
			if _, err := startTask(s, "closed"); !errors.Is(err, sdk.ErrSessionClosed) {
				t.Fatalf("allocator error obscured session lifetime: %v", err)
			}
		})
	}
}

func TestIdentityAllocationFailureAfterModelPreservesUsageWithoutUnassignedHistory(t *testing.T) {
	ctx := testkit.DeliveryContext(t)
	want := errors.New("identity authority unavailable")
	broker := &failingIdentityBroker{Broker: testkit.LifecycleBroker(t), err: want}
	var s *sdk.Session
	var observed error
	var executions atomic.Int32
	definition := &sdk.Agent{
		Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) {
			response := testkit.Batch(testkit.Call("native-call", "read_file"))
			messageInput := response.Message.Input()
			messageInput.Replay = model.NewReplay("test", "test", "endpoint", []model.JSON{model.NewJSON([]byte(`{}`))})
			response.Message = model.NewMessage(messageInput)
			response.Usage = model.Usage{InputTokens: 7, OutputTokens: 3, TotalTokens: 10}
			return response, nil
		})},
		Tools: []tool.Tool{tooltest.Fixture{Spec: testkit.Spec("read_file"), Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) {
			executions.Add(1)
			return tool.Text("must not execute"), nil
		}}},
		Callbacks: sdk.AgentCallbacks{
			BeforeModel: []sdk.BeforeModelCallback{func(c sdk.ModelRequestContext) error {
				broker.fail.Store(true)
				for i := 0; i <= 32; i++ {
					_, err := s.NewID(c, "probe")
					if errors.Is(err, want) {
						return nil
					}
					if err != nil {
						return err
					}
				}
				return errors.New("allocator did not exhaust its reserved batch")
			}},
			AfterModel: []sdk.AfterModelCallback{func(c sdk.ModelResultContext) {
				observed = c.Err
				if !c.Invoked {
					t.Error("model was not invoked before allocation failed")
				}
			}},
		},
	}
	s = testkit.NewDeliverySession(t, definition, sdk.SessionConfig{Messaging: broker})
	task, err := startTask(s, "read")
	if err != nil {
		t.Fatal(err)
	}
	result, err := task.Wait(ctx)
	if !errors.Is(err, want) || !errors.Is(observed, want) || executions.Load() != 0 {
		t.Fatalf("task error=%v observed=%v executions=%d", err, observed, executions.Load())
	}
	if result.ModelCalls != 1 || result.Usage.InputTokens != 7 || result.Usage.OutputTokens != 3 || result.Usage.TotalTokens != 10 {
		t.Fatalf("successful inference usage was lost: %+v", result)
	}
	if history := s.History(); history.Len() != 1 || history.At(0).Role() != model.User || history.At(0).Text() != "read" {
		t.Fatalf("unassigned tool invocation entered history: %+v", history)
	}
}

type cancellableIdentityBroker struct {
	*failingIdentityBroker
	block         atomic.Bool
	registrations atomic.Int32
	entered       chan struct{}
}

func (b *cancellableIdentityBroker) Register(ctx context.Context, id string) (messaging.Agent, error) {
	b.registrations.Add(1)
	return b.Broker.Register(ctx, id)
}

func (b *cancellableIdentityBroker) ReserveIDs(ctx context.Context, count int) ([]string, error) {
	if b.block.Load() {
		select {
		case b.entered <- struct{}{}:
		default:
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return b.failingIdentityBroker.ReserveIDs(ctx, count)
}

func TestRunLifetimeSpawnCancelsIdentityAllocationWithParent(t *testing.T) {
	ctx := testkit.DeliveryContext(t)
	exhausted := errors.New("exhausted local reservation")
	broker := &cancellableIdentityBroker{
		failingIdentityBroker: &failingIdentityBroker{Broker: testkit.LifecycleBroker(t), err: exhausted},
		entered:               make(chan struct{}, 1),
	}
	var s *sdk.Session
	spawned := make(chan error, 1)
	s = testkit.NewDeliverySession(t, &sdk.Agent{
		Parameters: agentctx.AgentParameters{SubagentLifetime: work.RunLifetime, Model: testkit.NewScriptedModel(t, "parent", testkit.CallsTool("spawn_agent", map[string]string{"name": "reviewer", "instruction": "review"}))},
		Subagents:  []*sdk.Agent{testkit.ChildDefinition("reviewer")},
		Callbacks: sdk.AgentCallbacks{
			// The spawn call has its identity; the child's must come from an authority that blocks.
			BeforeTool: []tool.BeforeCallCallback{func(c tool.CallContext) error {
				broker.fail.Store(true)
				for i := 0; ; i++ {
					_, err := s.NewID(c, "probe")
					if errors.Is(err, exhausted) {
						break
					}
					if err != nil || i >= 32 {
						return fmt.Errorf("expected exhausted allocator, attempt=%d err=%v", i, err)
					}
				}
				broker.block.Store(true)
				return nil
			}},
			AfterTool: []tool.AfterCallCallback{func(c tool.CallResultContext) { spawned <- c.Err }},
		},
	}, sdk.SessionConfig{Messaging: broker})
	parent, err := startTask(s, "delegate review")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-broker.entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	parent.Cancel()
	select {
	case err := <-spawned:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled spawn: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("parent cancellation did not cancel identity allocation")
	}
	if _, err := parent.Wait(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("parent cancellation: %v", err)
	}
	if len(s.Agents()) != 1 || broker.registrations.Load() != 1 {
		t.Fatalf("canceled spawn admitted a child: agents=%d registrations=%d", len(s.Agents()), broker.registrations.Load())
	}
	if err := s.Close(ctx); err != nil {
		t.Fatal(err)
	}
}

// A start that is still waiting for its identity holds the agent: the session
// is not idle. However that wait ends, the start reports why it did not run,
// the agent is released, and input queued meanwhile runs instead of it.
func TestPreparingTaskFencesCompetingStarts(t *testing.T) {
	unavailable := errors.New("identity authority unavailable")
	for _, tc := range []struct {
		name string
		want error
	}{
		{"failure", unavailable},
		{"pending input", sdk.ErrBusy},
		{"shutdown", sdk.ErrSessionClosed},
		{"deletion", sdk.ErrAgentDeleted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				defer cancel()
				hooks := &testkit.InboxHooks{}
				s, err := sdk.NewSession(t.Context(), &sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) {
					return testkit.Completion("done"), nil
				})}}, sdk.SessionConfig{Messaging: testkit.HookedBroker{Broker: testkit.LifecycleBroker(t), Hooks: hooks}})
				if err != nil {
					t.Fatal(err)
				}
				defer s.Close(context.Background())
				hooks.ExhaustReservedIDs(t, ctx, s)
				entered, release := make(chan struct{}), make(chan struct{})
				var first sync.Once
				hooks.OnReserveIDs(func(c context.Context) error {
					held := false
					first.Do(func() { held = true })
					if !held {
						return nil
					}
					close(entered)
					select {
					case <-release:
						if tc.name == "pending input" {
							return nil
						}
						return unavailable
					case <-c.Done():
						return c.Err()
					}
				})
				start := make(chan error, 1)
				go func() { start <- s.Start("rejected") }()
				select {
				case <-entered:
				case <-ctx.Done():
					t.Fatal("start never reached the identity authority")
				}
				if snapshot := s.Snapshot(); snapshot.State != sdk.AgentPreparingTask || snapshot.Task != nil {
					t.Fatalf("start has not admitted a task: %+v", snapshot)
				}
				if err := s.Start("competing"); !errors.Is(err, sdk.ErrBusy) {
					t.Fatalf("competing start: %v", err)
				}
				var queued *sdk.OperationHandle
				if tc.name == "pending input" {
					message := "queued"
					queued, err = s.Submit(ctx, sdk.Operation{Input: &sdk.UserMessage{Text: message}})
					if err != nil {
						t.Fatal(err)
					}
				}
				idle := make(chan error, 1)
				go func() { idle <- s.WaitIdle(ctx) }()
				synctest.Wait()
				select {
				case err := <-idle:
					t.Fatalf("WaitIdle returned during admission: %v", err)
				default:
				}
				switch tc.name {
				case "shutdown":
					s.Cancel()
				case "deletion":
					if err := s.Delete(ctx); err != nil {
						t.Fatal(err)
					}
				default:
					close(release)
				}
				if err := <-start; !errors.Is(err, tc.want) {
					t.Errorf("Start returned %v, want %v", err, tc.want)
				}
				if err := <-idle; err != nil {
					t.Fatal("WaitIdle after rejected start:", err)
				}
				if queued == nil {
					if len(sdk.RunSlotForTest(s)) != 0 {
						t.Fatal("rejected start admitted a task")
					}
				} else {
					taskErr := queued.Wait(ctx)
					task := s.CurrentRunForTest()
					err = taskErr
					if err != nil || task == nil || len(sdk.RunSlotForTest(s)) != 1 || s.History().Len() == 0 || s.History().At(0).Text() != "queued" {
						t.Fatalf("queued input was not delivered: task=%v err=%v", task, err)
					}
				}
			})
		})
	}
}
