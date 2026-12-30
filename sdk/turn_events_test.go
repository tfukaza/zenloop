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

	"github.com/tfukaza/zenloop/sdk/tool/tooltest"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
)

func TestTurnEndFollowsForegroundBatchAndPrecedesReview(t *testing.T) {
	waitCtx, cancelWait := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancelWait()
	var calls atomic.Int32
	var events []string
	var turns []int
	var taskTotals map[string]float64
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
		ReviewTaskResult: func(sdk.TaskEndContext) (sdk.TaskEndDecision, error) {
			if events[len(events)-1] != "turn_end" {
				t.Error("review preceded turn end")
			}
			return sdk.TaskEndDecision{}, nil
		}}}, traceEvents(t, []func(traceObservation){func(c traceObservation) {
		if c.Event.Attributes["agent_id"] != s.ID() || c.Event.Attributes["task_id"] == "" {
			t.Error("missing event identity")
		}
		events = append(events, c.Event.Kind)
		if c.Event.Kind == "task_end" {
			taskTotals = c.Event.Measurements
		}
		if c.Event.Kind == "tool_end" {
			ended++
		}
		if c.Event.Kind == "turn_end" {
			if len(turns) == 0 {
				select {
				case turnEnded <- struct{}{}:
				default:
				}
			}
			if c.Event.Attributes["outcome"] != "success" {
				t.Errorf("recoverable tool error became failed turn: %v", c.Event.Attributes["outcome"])
			}
			turns = append(turns, int(c.Event.Measurements["model_call"]))
		}
		if c.Event.Kind == "turn_end" && len(turns) == 1 {
			history := s.History()
			if ended != 2 || history.At(history.Len()-1).Role() != model.Tool {
				t.Error("turn ended before tool results committed")
			}
		}
	}}))
	task, err := startTask(s, "use tools")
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
	result, err := task.Wait(waitCtx)
	if err != nil {
		t.Fatal(err)
	}
	if taskTotals["model_calls"] != 2 || taskTotals["tool_calls"] != 2 ||
		int(taskTotals["model_calls"]) != result.ModelCalls || int(taskTotals["tool_calls"]) != result.ToolCalls {
		t.Fatalf("task trace totals=%v, result model calls=%d tool calls=%d", taskTotals, result.ModelCalls, result.ToolCalls)
	}
	if _, ok := taskTotals["model_call"]; ok {
		t.Fatalf("task trace includes a model call ordinal: %v", taskTotals)
	}
	if !reflect.DeepEqual(turns, []int{1, 2}) {
		t.Fatalf("turn numbers=%v", turns)
	}
	var boundaries []string
	for _, e := range events {
		if e == "turn_end" || e == "task_end" {
			boundaries = append(boundaries, e)
		}
	}
	if !reflect.DeepEqual(boundaries, []string{"turn_end", "turn_end", "task_end"}) {
		t.Fatalf("boundaries=%v", boundaries)
	}
}

func TestTurnEndForStartedModelFailures(t *testing.T) {
	waitCtx, cancelWait := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancelWait()
	for _, stage := range []string{"provider", "invalid response", "output limit", "before model", "prepare context", "cancellation"} {
		t.Run(stage, func(t *testing.T) {
			starts, ends := 0, 0
			var taskTotals map[string]float64
			failure := errors.New("failed")
			callbacks := sdk.AgentCallbacks{}
			provider := traceEvents(t, []func(traceObservation){func(c traceObservation) {
				if c.Event.Kind == "task_end" {
					taskTotals = c.Event.Measurements
				}
				if c.Event.Kind == "model_start" {
					starts++
				}
				if c.Event.Kind == "turn_end" {
					ends++
					wantOutcome := "error"
					if stage == "cancellation" {
						wantOutcome = "canceled"
					}
					if c.Event.Attributes["outcome"] != wantOutcome {
						t.Errorf("turn outcome=%q want %q", c.Event.Attributes["outcome"], wantOutcome)
					}
				}
			}})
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
			})}, Callbacks: callbacks}, provider)
			task, err := startTask(s, "work")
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
			result, err := task.Wait(waitCtx)
			if !errors.Is(err, wantErr) {
				t.Fatalf("task error=%v want %v", err, wantErr)
			}
			want := 1
			if stage == "before model" || stage == "prepare context" {
				want = 0
			}
			if starts != want || ends != want {
				t.Fatalf("model starts=%d turn ends=%d want=%d", starts, ends, want)
			}
			modelCalls, hasModelCalls := taskTotals["model_calls"]
			toolCalls, hasToolCalls := taskTotals["tool_calls"]
			if !hasModelCalls || !hasToolCalls || modelCalls != float64(want) || toolCalls != 0 ||
				int(modelCalls) != result.ModelCalls || int(toolCalls) != result.ToolCalls {
				t.Fatalf("task trace totals=%v, result model calls=%d tool calls=%d", taskTotals, result.ModelCalls, result.ToolCalls)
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
	})}, Callbacks: sdk.AgentCallbacks{}}, traceEvents(t, []func(traceObservation){func(c traceObservation) {
		if c.Event.Kind == "turn_end" && int(c.Event.Measurements["model_call"]) == 1 {
			turnOnce.Do(func() { close(turnEnded) })
		}
		if c.Event.Kind == "work_end" {
			close(workEnded)
		}
	}}))
	task, err := startTask(s, "launch background work")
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
	events := []string{}
	s := mustSession(t, sdk.Agent{OutputSchema: map[string]any{"type": "object", "properties": map[string]any{"summary": map[string]any{"type": "string"}}, "required": []string{"summary"}, "additionalProperties": false}, Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) {
		return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "result", Name: "submit_result", Arguments: json.RawMessage(`{"summary":"done"}`)})}}), StopReason: model.ToolCalls}, nil
	})}, Callbacks: sdk.AgentCallbacks{ReviewTaskResult: func(sdk.TaskEndContext) (sdk.TaskEndDecision, error) {
		if events[len(events)-1] != "turn_end" {
			t.Error("review preceded turn end")
		}
		return sdk.TaskEndDecision{}, nil
	}}}, traceEvents(t, []func(traceObservation){func(c traceObservation) { events = append(events, c.Event.Kind) }}))
	task, err := startTask(s, "return a summary")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	result, err := task.Wait(ctx)
	if err != nil || string(result.Output) != `{"summary":"done"}` {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	var ordered []string
	for _, kind := range events {
		if kind == "tool_end" || kind == "turn_end" || kind == "task_end" {
			ordered = append(ordered, kind)
		}
	}
	if !reflect.DeepEqual(ordered, []string{"tool_end", "turn_end", "task_end"}) {
		t.Fatalf("events=%v", ordered)
	}
}

func TestTurnEndPreservesUsageAndIdentityForRootAndChild(t *testing.T) {
	for _, childCase := range []bool{false, true} {
		t.Run(map[bool]string{false: "root", true: "child"}[childCase], func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			type observed struct {
				call          int
				agent, parent string
				usage         model.Usage
			}
			var mu sync.Mutex
			observations := make(map[string][]observed)
			var calls atomic.Int32
			worker := &sdk.Agent{Name: "worker", Description: "worker", Tools: []tool.Tool{tooltest.Fixture{Spec: spec("noop"), Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) { return tool.Text("ok"), nil }}}, Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) {
				response := completion("answer")
				if calls.Add(1) == 1 {
					response = batch(call("one", "noop"))
				}
				response.Usage = model.Usage{InputTokens: 3, OutputTokens: 2, TotalTokens: 5, ReasoningTokens: new(int64(1))}
				return response, nil
			})}}
			provider := traceEvents(t, []func(traceObservation){func(c traceObservation) {
				if c.Event.Kind != "turn_end" {
					return
				}
				event := observed{
					call:   int(c.Event.Measurements["model_call"]),
					agent:  c.Event.Attributes["agent_id"],
					parent: c.Event.Attributes["parent_id"],
					usage:  eventUsage(c.Event),
				}
				taskID := c.Event.Attributes["task_id"]
				mu.Lock()
				observations[taskID] = append(observations[taskID], event)
				mu.Unlock()
				c.Event.Measurements["model.reasoning_tokens"] = 999
			}})
			root := worker
			if childCase {
				root = &sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) { return completion("ack"), nil })}, Subagents: []*sdk.Agent{worker}}
			}
			s := mustSession(t, *root, provider)
			var task *sdk.Task
			var err error
			if childCase {
				_, task = assignChild(t, s, "worker", "work")
			} else if task, err = startTask(s, "work"); err != nil {
				t.Fatal(err)
			}
			result, err := task.Wait(ctx)
			if err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			turns := append([]observed(nil), observations[task.ID()]...)
			mu.Unlock()
			if len(turns) != 2 {
				t.Fatalf("turns=%+v", turns)
			}
			for i, event := range turns {
				u := event.usage
				if u.ReasoningTokens == nil || *u.ReasoningTokens != 1 || u.InputTokens != 3 || u.OutputTokens != 2 {
					t.Errorf("per-turn usage missing: %+v", u)
				}
				if event.call != i+1 || event.agent != task.AgentID() {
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
