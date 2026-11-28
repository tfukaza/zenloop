package sdk_test

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tfukaza/zenloop/sdk/tool/tooltest"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/work"
)

func readableIdentity(id, prefix string) bool {
	return regexp.MustCompile(`^` + regexp.QuoteMeta(prefix) + `-[a-z]+-[a-z]+-[a-z]+-[1-9][0-9]*$`).MatchString(id)
}

func identityPromptSuffix(id string) string {
	return "<agent-identity>\nYour unique agent name is " + id + ".\nUse this exact identifier when referring to yourself.\n</agent-identity>"
}

func TestAgentIdentityRemainsLastDuringTaskContinuation(t *testing.T) {
	ctx := deliveryContext(t)
	var id string
	requests, reviews := 0, 0
	s := mustSession(t, sdk.Agent{Name: "reviewer", Parameters: agentctx.AgentParameters{Model: modelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		requests++
		if !strings.HasSuffix(r.SystemPrompt(), identityPromptSuffix(id)) {
			t.Errorf("request %d does not end with agent identity: %s", requests, r.SystemPrompt())
		}
		const feedback = "<task-continuation>\nCheck the result once more.\n</task-continuation>"
		if requests == 1 && strings.Contains(r.SystemPrompt(), "<task-continuation>") {
			t.Error("first request unexpectedly contains continuation")
		}
		if requests == 2 && (!strings.Contains(r.SystemPrompt(), feedback) || strings.Index(r.SystemPrompt(), feedback) > strings.LastIndex(r.SystemPrompt(), "<agent-identity>")) {
			t.Errorf("continuation feedback missing or follows identity: %s", r.SystemPrompt())
		}
		if requests > 2 {
			return model.Response{}, errors.New("unexpected extra generation")
		}
		return completion("candidate"), nil
	})}, Callbacks: sdk.AgentCallbacks{ReviewTaskResult: func(sdk.TaskEndContext) (sdk.TaskEndDecision, error) {
		reviews++
		return sdk.TaskEndDecision{Continue: reviews == 1, Feedback: "Check the result once more."}, nil
	}}})
	id = s.ID()
	task, err := sdk.StartTaskForTest(s, "review")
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
	ctx := deliveryContext(t)
	var id string
	var requests atomic.Int32
	s := mustSession(t, sdk.Agent{
		Name: "reviewer/../../<unsafe>",
		Parameters: agentctx.AgentParameters{Model: modelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
			requests.Add(1)
			if !strings.HasSuffix(r.SystemPrompt(), identityPromptSuffix(id)) {
				t.Errorf("identity is not the final system section: %s", r.SystemPrompt())
			}
			if strings.Count(r.SystemPrompt(), "<agent-identity>") != 1 {
				t.Errorf("duplicate identity section: %s", r.SystemPrompt())
			}
			return completion("done"), nil
		})},
		Callbacks: sdk.AgentCallbacks{
			SystemPrompt:   func(sdk.PromptContext) (string, error) { return "custom guidance", nil },
			SystemMetadata: func(sdk.PromptContext) (string, error) { return "custom metadata", nil },
		},
	})
	id = s.ID()
	if !regexp.MustCompile(`^[A-Za-z0-9_-]+-[a-z]+-[a-z]+-[a-z]+-[1-9][0-9]*$`).MatchString(id) {
		t.Fatalf("unsafe or unreadable agent identity %q", id)
	}
	for _, text := range []string{"first task", "follow-up"} {
		task, err := sdk.StartTaskForTest(s, text)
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
	ctx := deliveryContext(t)
	observed := make(chan string, 2)
	child := &sdk.Agent{Name: "reviewer", Description: "Reviews code", Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) {
		return completion("reviewed"), nil
	})}, Callbacks: sdk.AgentCallbacks{BeforeModel: []sdk.BeforeModelCallback{func(c sdk.ModelRequestContext) error {
		if !strings.HasSuffix(c.Request.Request().SystemPrompt(), identityPromptSuffix(c.Agent.ID)) {
			t.Error("child prompt does not identify its own instance")
		}
		observed <- c.Agent.ID
		return nil
	}}}}
	s := mustSession(t, sdk.Agent{Name: "root", Subagents: []*sdk.Agent{child}, Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) {
		return completion("acknowledged"), nil
	})}})
	seen := map[string]bool{s.ID(): true}
	for range 2 {
		agent, task, err := sdk.SpawnForTest(s, "reviewer", "review", sdk.SpawnOptions{})
		if err != nil {
			t.Fatal(err)
		}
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
	}
	if err := s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestReadableToolIdentitiesPreserveNativeCorrelation(t *testing.T) {
	ctx := deliveryContext(t)
	var modelIDs, beforeIDs, executedIDs, afterIDs []string
	step := 0
	s := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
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
			return batch(call("native-1", "read_file")), nil
		}
		if step != 3 {
			return model.Response{}, errors.New("unexpected extra generation")
		}
		return completion("done"), nil
	})}, Tools: []tool.Tool{tooltest.Fixture{Spec: spec("read_file"), Fn: func(c tool.Context, _ json.RawMessage) (json.RawMessage, error) {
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
		BeforeTool: []sdk.BeforeToolCallback{func(c sdk.ToolCallContext) error { beforeIDs = append(beforeIDs, c.CallID); return nil }},
		AfterTool:  []sdk.AfterToolCallback{func(c sdk.ToolResultContext) { afterIDs = append(afterIDs, c.CallID) }},
	}})
	task, err := sdk.StartTaskForTest(s, "read twice")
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
			ctx := deliveryContext(t)
			entered := make(chan string, 1)
			release := make(chan struct{})
			var invocationID string
			var calls atomic.Int32
			wrapped, err := tool.WithExecution(tooltest.Fixture{Spec: spec("slow"), Fn: func(c tool.Context, _ json.RawMessage) (json.RawMessage, error) {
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
			s := mustSession(t, sdk.Agent{Tools: []tool.Tool{wrapped}, Parameters: agentctx.AgentParameters{Model: modelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
				n := calls.Add(1)
				if source == "model" && n == 1 {
					return batch(model.NewToolCall(model.ToolCallInput{ID: "native-bg", Name: "slow", Arguments: json.RawMessage(`{"background":true}`)})), nil
				}
				if source == "model" && n == 2 {
					result := r.Messages().At(2).ToolResults().At(0)
					if result.HasWork() == false || result.CallID() != result.Work().ID {
						t.Errorf("launch introduced a second identity: %+v", result)
					}
					return completion("launched"), nil
				}
				found := false
				for _, msg := range r.Messages().All() {
					found = found || strings.Contains(msg.Text(), `<background-result id="`+invocationID+`"`)
				}
				if !found {
					t.Errorf("completion lost invocation identity %q", invocationID)
				}
				return completion("acknowledged"), nil
			})}, Callbacks: sdk.AgentCallbacks{BeforeTool: []sdk.BeforeToolCallback{func(c sdk.ToolCallContext) error {
				if c.CallID != c.WorkID {
					t.Errorf("callback call=%q work=%q", c.CallID, c.WorkID)
				}
				return nil
			}}}})
			var handle *sdk.ToolRun
			if source == "model" {
				task, err := sdk.StartTaskForTest(s, "launch")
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
			ctx := deliveryContext(t)
			want := errors.New("identity authority unavailable")
			broker := &failingIdentityBroker{Broker: lifecycleBroker(t), err: want}
			failed := make(chan string, 1)
			var failures atomic.Int32
			s := newDeliverySession(t, &sdk.Agent{Callbacks: sdk.AgentCallbacks{}}, sdk.SessionConfig{Messaging: broker}, traceEvents(t, []func(traceObservation){func(c traceObservation) {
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
				if task, err := sdk.StartTaskForTest(s, message); task != nil || !errors.Is(err, want) {
					t.Fatalf("task=%v err=%v", task, err)
				}
			} else {
				handle, err := s.Submit(ctx, sdk.Operation{Message: &message})
				if err != nil {
					t.Fatal(err)
				}
				if task, err := handle.Wait(ctx); task != nil || !errors.Is(err, want) {
					t.Fatalf("queued task=%v err=%v", task, err)
				}
				select {
				case err := <-failed:
					if err != "error" {
						t.Fatalf("scheduling failure outcome: %v", err)
					}
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
				if s.Snapshot().Status != sdk.AgentFailed {
					t.Fatalf("agent was not fenced: %+v", s.Snapshot())
				}
				if _, err := s.Submit(ctx, sdk.Operation{Message: &message}); !errors.Is(err, sdk.ErrAgentFailed) {
					t.Fatalf("failed agent accepted another operation: %v", err)
				}
			}
			if len(s.Tasks()) != 0 || s.History().Len() != 0 {
				t.Fatalf("failed allocation admitted work: tasks=%d history=%d", len(s.Tasks()), s.History().Len())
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
			if _, err := sdk.StartTaskForTest(s, "closed"); !errors.Is(err, sdk.ErrSessionClosed) {
				t.Fatalf("allocator error obscured session lifetime: %v", err)
			}
		})
	}
}

func TestIdentityAllocationFailureAfterModelPreservesUsageWithoutUnassignedHistory(t *testing.T) {
	ctx := deliveryContext(t)
	want := errors.New("identity authority unavailable")
	broker := &failingIdentityBroker{Broker: lifecycleBroker(t), err: want}
	var s *sdk.Session
	var observed error
	var executions atomic.Int32
	definition := &sdk.Agent{
		Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) {
			response := batch(call("native-call", "read_file"))
			messageInput := response.Message.Input()
			messageInput.Replay = model.NewReplay("test", "test", "endpoint", []model.JSON{model.NewJSON([]byte(`{}`))})
			response.Message = model.NewMessage(messageInput)
			response.Usage = model.Usage{InputTokens: 7, OutputTokens: 3, TotalTokens: 10}
			return response, nil
		})},
		Tools: []tool.Tool{tooltest.Fixture{Spec: spec("read_file"), Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) {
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
	s = newDeliverySession(t, definition, sdk.SessionConfig{Messaging: broker})
	task, err := sdk.StartTaskForTest(s, "read")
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

func TestTaskLifetimeSpawnCancelsIdentityAllocationWithParent(t *testing.T) {
	ctx := deliveryContext(t)
	exhausted := errors.New("exhausted local reservation")
	broker := &cancellableIdentityBroker{
		failingIdentityBroker: &failingIdentityBroker{Broker: lifecycleBroker(t), err: exhausted},
		entered:               make(chan struct{}, 1),
	}
	parentEntered := make(chan struct{})
	s := newDeliverySession(t, &sdk.Agent{
		Parameters: agentctx.AgentParameters{Model: modelFunc(func(ctx context.Context, _ model.Request) (model.Response, error) {
			close(parentEntered)
			<-ctx.Done()
			return model.Response{}, ctx.Err()
		})},
		Subagents: []*sdk.Agent{childDefinition("reviewer")},
	}, sdk.SessionConfig{Messaging: broker})
	parent, err := sdk.StartTaskForTest(s, "wait for cancellation")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-parentEntered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	broker.fail.Store(true)
	for i := 0; ; i++ {
		_, err := s.NewID(ctx, "probe")
		if errors.Is(err, exhausted) {
			break
		}
		if err != nil || i >= 32 {
			t.Fatalf("expected exhausted allocator, attempt=%d err=%v", i, err)
		}
	}
	broker.block.Store(true)
	type spawnResult struct {
		agent *sdk.Session
		task  *sdk.Task
		err   error
	}
	finished := make(chan spawnResult, 1)
	go func() {
		agent, task, err := sdk.SpawnForTest(s, "reviewer", "review", sdk.SpawnOptions{Lifetime: work.TaskLifetime})
		finished <- spawnResult{agent: agent, task: task, err: err}
	}()
	select {
	case <-broker.entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	parent.Cancel()
	select {
	case result := <-finished:
		if result.agent != nil || result.task != nil || !errors.Is(result.err, context.Canceled) {
			t.Fatalf("canceled spawn: %+v", result)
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
