package sdk_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/internal/tooltest"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
)

func TestTurnEndFollowsForegroundBatchAndPrecedesReview(t *testing.T) {
	waitCtx, cancelWait := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancelWait()
	var calls atomic.Int32
	var events []sdk.EventKind
	var turns []int
	ended := 0
	started := make(chan struct{}, 2)
	release := make(chan struct{})
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
	turnEnded := make(chan struct{}, 1)
	var s *sdk.Session
	implementation := func(name string) tool.Tool {
		return tooltest.Fixture{Spec: spec(name), Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) {
			started <- struct{}{}
			select {
			case <-release:
			case <-waitCtx.Done():
				return nil, waitCtx.Err()
			}
			if name == "b" {
				return nil, errors.New("recoverable tool error")
			}
			return tool.Text("result"), nil
		}}
	}
	s = mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) {
		if calls.Add(1) == 1 {
			return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{call("one", "a"), call("two", "b")}}), StopReason: model.ToolCalls}, nil
		}
		return completion("answer"), nil
	})}, Tools: []tool.Tool{implementation("a"), implementation("b")}, Callbacks: sdk.AgentCallbacks{
		OnEvent: []sdk.EventCallback{func(c sdk.EventContext) {
			if c.Agent.ID != s.ID() || c.TaskID == "" {
				t.Error("missing event identity")
			}
			events = append(events, c.Event.Kind)
			if c.Event.Kind == sdk.ToolEnd {
				ended++
			}
			if c.Event.Kind == sdk.TurnEnd {
				if len(turns) == 0 {
					select {
					case turnEnded <- struct{}{}:
					default:
					}
				}
				if c.Event.Err != nil {
					t.Errorf("recoverable tool error became failed turn: %v", c.Event.Err)
				}
				turns = append(turns, c.Event.ModelCall)
			}
			if c.Event.Kind == sdk.TurnEnd && len(turns) == 1 {
				history := s.History()
				if ended != 2 || history.At(history.Len()-1).Role() != model.Tool {
					t.Error("turn ended before tool results committed")
				}
			}
		}}, ReviewTaskResult: func(sdk.TaskEndContext) (sdk.TaskEndDecision, error) {
			if events[len(events)-1] != sdk.TurnEnd {
				t.Error("review preceded turn end")
			}
			return sdk.TaskEndDecision{}, nil
		}}})
	task, err := sdk.StartTaskForTest(s, "use tools")
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		awaitSignal(t, started, "tool entry")
	}
	select {
	case <-turnEnded:
		t.Fatal("turn ended while foreground tools were blocked")
	default:
	}
	releaseOnce.Do(func() { close(release) })
	if _, err = task.Wait(waitCtx); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(turns, []int{1, 2}) {
		t.Fatalf("turn numbers=%v", turns)
	}
	var boundaries []sdk.EventKind
	for _, e := range events {
		if e == sdk.TurnEnd || e == sdk.TaskEnd {
			boundaries = append(boundaries, e)
		}
	}
	if !reflect.DeepEqual(boundaries, []sdk.EventKind{sdk.TurnEnd, sdk.TurnEnd, sdk.TaskEnd}) {
		t.Fatalf("boundaries=%v", boundaries)
	}
}

func TestTurnEndForStartedModelFailures(t *testing.T) {
	waitCtx, cancelWait := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancelWait()
	for _, stage := range []string{"provider", "invalid response", "output limit", "before model", "prepare context", "cancellation"} {
		t.Run(stage, func(t *testing.T) {
			starts, ends := 0, 0
			failure := errors.New("failed")
			callbacks := sdk.AgentCallbacks{OnEvent: []sdk.EventCallback{func(c sdk.EventContext) {
				if c.Event.Kind == sdk.ModelStart {
					starts++
				}
				if c.Event.Kind == sdk.TurnEnd {
					ends++
					if c.Event.Err == nil {
						t.Error("turn failure unreported")
					}
				}
			}}}
			if stage == "before model" {
				callbacks.BeforeModel = []sdk.BeforeModelCallback{func(sdk.ModelRequestContext) error { return failure }}
			}
			if stage == "prepare context" {
				callbacks.PrepareContext = func(sdk.ModelCallContext) (sdk.ContextPreparation, error) { return sdk.ContextPreparation{}, failure }
			}
			entered := make(chan struct{})
			s := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(ctx context.Context, _ model.Request) (model.Response, error) {
				switch stage {
				case "invalid response":
					return model.Response{}, nil
				case "output limit":
					return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant}), StopReason: model.OutputLimit}, nil
				case "cancellation":
					close(entered)
					<-ctx.Done()
					return model.Response{}, ctx.Err()
				default:
					return model.Response{}, failure
				}
			})}, Callbacks: callbacks})
			task, err := sdk.StartTaskForTest(s, "work")
			if err != nil {
				t.Fatal(err)
			}
			if stage == "cancellation" {
				awaitSignal(t, entered, "model entry")
				task.Cancel()
			}
			wantErr := failure
			switch stage {
			case "invalid response":
				wantErr = sdk.ErrInvalidResponse
			case "output limit":
				wantErr = sdk.ErrOutputLimit
			case "cancellation":
				wantErr = context.Canceled
			}
			if _, err = task.Wait(waitCtx); !errors.Is(err, wantErr) {
				t.Fatalf("task error=%v want %v", err, wantErr)
			}
			want := 1
			if stage == "before model" || stage == "prepare context" {
				want = 0
			}
			if starts != want || ends != want {
				t.Fatalf("model starts=%d turn ends=%d want=%d", starts, ends, want)
			}
		})
	}
}

func TestTurnEndDoesNotWaitForBackgroundExecution(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	entered, release, turnEnded, workEnded := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	var releaseOnce, turnOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
	background, err := tool.WithExecution(tooltest.Fixture{Spec: spec("hold"), Fn: func(c tool.Context, _ json.RawMessage) (json.RawMessage, error) {
		close(entered)
		select {
		case <-release:
			return tool.Text("done"), nil
		case <-c.Done():
			return nil, c.Err()
		}
	}}, tool.ExecutionOptions{Mode: tool.BackgroundOnly})
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	s := mustSession(t, sdk.Agent{Tools: []tool.Tool{background}, Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) {
		if calls.Add(1) == 1 {
			return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{call("one", "hold")}}), StopReason: model.ToolCalls}, nil
		}
		return completion("answer"), nil
	})}, Callbacks: sdk.AgentCallbacks{OnEvent: []sdk.EventCallback{func(c sdk.EventContext) {
		if c.Event.Kind == sdk.TurnEnd && c.Event.ModelCall == 1 {
			turnOnce.Do(func() { close(turnEnded) })
		}
		if c.Event.Kind == sdk.WorkEnd {
			close(workEnded)
		}
	}}}})
	task, err := sdk.StartTaskForTest(s, "launch background work")
	if err != nil {
		t.Fatal(err)
	}
	awaitSignal(t, entered, "background entry")
	awaitSignal(t, turnEnded, "launch turn end")
	select {
	case <-workEnded:
		t.Fatal("background work ended before release")
	default:
	}
	releaseOnce.Do(func() { close(release) })
	if _, err = task.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if err = s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	awaitSignal(t, workEnded, "background completion")
}

func TestStructuredTurnEndPrecedesCompletionReview(t *testing.T) {
	events := []sdk.EventKind{}
	s := mustSession(t, sdk.Agent{OutputSchema: map[string]any{"type": "object", "properties": map[string]any{"summary": map[string]any{"type": "string"}}, "required": []string{"summary"}, "additionalProperties": false}, Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) {
		return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "result", Name: "submit_result", Arguments: json.RawMessage(`{"summary":"done"}`)})}}), StopReason: model.ToolCalls}, nil
	})}, Callbacks: sdk.AgentCallbacks{OnEvent: []sdk.EventCallback{func(c sdk.EventContext) { events = append(events, c.Event.Kind) }}, ReviewTaskResult: func(sdk.TaskEndContext) (sdk.TaskEndDecision, error) {
		if events[len(events)-1] != sdk.TurnEnd {
			t.Error("review preceded turn end")
		}
		return sdk.TaskEndDecision{}, nil
	}}})
	task, err := sdk.StartTaskForTest(s, "return a summary")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	result, err := task.Wait(ctx)
	if err != nil || string(result.Output) != `{"summary":"done"}` {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	var ordered []sdk.EventKind
	for _, kind := range events {
		if kind == sdk.ToolEnd || kind == sdk.TurnEnd || kind == sdk.TaskEnd {
			ordered = append(ordered, kind)
		}
	}
	if !reflect.DeepEqual(ordered, []sdk.EventKind{sdk.ToolEnd, sdk.TurnEnd, sdk.TaskEnd}) {
		t.Fatalf("events=%v", ordered)
	}
}

func TestTurnEndUsesEffectiveObserverForRootAndChild(t *testing.T) {
	for _, childCase := range []bool{false, true} {
		t.Run(map[bool]string{false: "root", true: "child"}[childCase], func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			type observed struct {
				call, sink    int
				agent, parent string
			}
			var observations []observed
			var calls atomic.Int32
			worker := &sdk.Agent{Name: "worker", Description: "worker", Tools: []tool.Tool{tooltest.Fixture{Spec: spec("noop"), Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) { return tool.Text("ok"), nil }}}, Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) {
				response := completion("answer")
				if calls.Add(1) == 1 {
					response = batch(call("one", "noop"))
				}
				response.Usage = model.Usage{InputTokens: 3, OutputTokens: 2, TotalTokens: 5, ReasoningTokens: new(int64(1))}
				return response, nil
			})}, Callbacks: sdk.AgentCallbacks{OnEvent: []sdk.EventCallback{func(c sdk.EventContext) {
				if c.Event.Kind == sdk.TurnEnd {
					t.Error("turn used baseline observer")
				}
			}}, Configure: func(c sdk.ConfigurationContext) (sdk.AgentUpdate, error) {
				sink := c.ModelCall
				observer := []sdk.EventCallback{func(c sdk.EventContext) {
					if c.Event.Kind != sdk.TurnEnd {
						return
					}
					observations = append(observations, observed{call: c.Event.ModelCall, sink: sink, agent: c.Agent.ID, parent: c.Agent.ParentID})
					c.Agent.Name = "mutated"
					if c.Event.Usage.ReasoningTokens == nil || *c.Event.Usage.ReasoningTokens != 1 || c.Event.Usage.InputTokens != 3 || c.Event.Usage.OutputTokens != 2 {
						t.Errorf("per-turn usage missing: %+v", c.Event.Usage)
					} else {
						*c.Event.Usage.ReasoningTokens = 999
					}
				}}
				return sdk.AgentUpdate{Callbacks: sdk.AgentCallbacksUpdate{OnEvent: &observer}}, nil
			}}}
			root := worker
			if childCase {
				root = &sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) { return completion("ack"), nil })}, Subagents: []*sdk.Agent{worker}}
			}
			s := mustSession(t, *root)
			var task *sdk.Task
			var err error
			if childCase {
				_, task, err = sdk.SpawnForTest(s, "worker", "work", sdk.SpawnOptions{})
			} else {
				task, err = sdk.StartTaskForTest(s, "work")
			}
			if err != nil {
				t.Fatal(err)
			}
			result, err := task.Wait(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if len(observations) != 2 {
				t.Fatalf("turns=%+v", observations)
			}
			for i, event := range observations {
				if event.call != i+1 || event.sink != i+1 || event.agent != task.AgentID() {
					t.Fatalf("wrong observer/identity: %+v", event)
				}
				if childCase && event.parent != s.ID() {
					t.Fatalf("parent identity: %+v", event)
				}
			}
			if result.Usage.ReasoningTokens == nil || *result.Usage.ReasoningTokens != 2 {
				t.Fatalf("observer mutated usage: %+v", result.Usage)
			}
		})
	}
}
