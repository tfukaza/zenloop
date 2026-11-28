package sdk_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/tool/tooltest"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/work"
)

func TestLifecycleCallbackOrderAndSnapshots(t *testing.T) {
	var order []string
	s := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		order = append(order, "generate")
		if r.Messages().At(0).Text() != "question" {
			t.Errorf("request mutated: %+v", r.Messages())
		}
		response := completion("answer")
		response.Usage.ReasoningTokens = new(int64(7))
		return response, nil
	})}, Callbacks: sdk.AgentCallbacks{
		BeforeTask: []sdk.BeforeTaskCallback{func(c sdk.TaskContext) error {
			order = append(order, "before-task")
			if c.TaskID == "" || c.Agent.ID == "" {
				t.Error("missing identity")
			}
			return nil
		}},
		BeforeModel: []sdk.BeforeModelCallback{func(c sdk.ModelRequestContext) error {
			order = append(order, "before-model")
			r := c.Request.Request()
			edited := r.Messages().At(0).Input()
			edited.Text = "changed"
			c.Agent.Name = "changed"
			return nil
		}},
		AfterModel: []sdk.AfterModelCallback{func(c sdk.ModelResultContext) {
			order = append(order, "after-model")
			if !c.Invoked || c.Err != nil || c.ModelCall != 1 || c.Response.Message.Text() != "answer" {
				t.Errorf("outcome: %+v", c)
			}
			{
				input := c.Response.Message.Input()
				input.Text = "changed"
				c.Response.Message = model.NewMessage(input)
			}
			*c.Response.Usage.ReasoningTokens = 999
		}},
		AfterTask: []sdk.AfterTaskCallback{func(c sdk.TaskResultContext) {
			order = append(order, "after-task")
			if c.Status != sdk.TaskCompleted || c.Err != nil || c.Result.Text != "answer" {
				t.Errorf("outcome: %+v", c)
			}
			c.Result.Text = "changed"
			*c.Result.Usage.ReasoningTokens = 888
		}},
	}})
	task, err := sdk.StartTaskForTest(s, "question")
	if err != nil {
		t.Fatal(err)
	}
	result, err := task.Wait(t.Context())
	if err != nil || result.Text != "answer" || *result.Usage.ReasoningTokens != 7 {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	want := []string{"before-task", "before-model", "generate", "after-model", "after-task"}
	if !reflect.DeepEqual(order, want) {
		t.Fatalf("order %v", order)
	}
	if got := s.History(); got.At(got.Len()-1).Text() != "answer" {
		t.Fatalf("mutated history: %+v", got)
	}
}

func TestLifecycleGateFailures(t *testing.T) {
	denied := errors.New("denied")
	for _, stage := range []string{"task", "model", "cancel-model"} {
		t.Run(stage, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			generates, afterTask, afterModel := 0, 0, 0
			want := denied
			if stage == "cancel-model" {
				want = context.Canceled
			}
			callbacks := sdk.AgentCallbacks{AfterTask: []sdk.AfterTaskCallback{func(c sdk.TaskResultContext) {
				afterTask++
				if !errors.Is(c.Err, want) {
					t.Errorf("error = %v", c.Err)
				}
			}}, AfterModel: []sdk.AfterModelCallback{func(c sdk.ModelResultContext) {
				afterModel++
				if c.Invoked || !errors.Is(c.Err, want) {
					t.Errorf("unexpected outcome %+v", c)
				}
			}}}
			if stage == "task" {
				callbacks.BeforeTask = []sdk.BeforeTaskCallback{func(sdk.TaskContext) error { return denied }}
			} else {
				callbacks.BeforeModel = []sdk.BeforeModelCallback{func(sdk.ModelRequestContext) error {
					if stage == "cancel-model" {
						cancel()
						return nil
					}
					return denied
				}}
			}
			s, err := sdk.NewSession(ctx, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) {
				generates++
				return completion("bad"), nil
			})}, Callbacks: callbacks}, sdk.SessionConfig{WorkingDir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close(context.Background())
			task, err := sdk.StartTaskForTest(s, "go")
			if err != nil {
				t.Fatal(err)
			}
			_, err = task.Wait(t.Context())

			if !errors.Is(err, want) || generates != 0 || afterTask != 1 {
				t.Fatalf("err=%v calls=%d after=%d", err, generates, afterTask)
			}
			expected := 1
			if stage == "task" {
				expected = 0
			}
			if afterModel != expected {
				t.Fatalf("model after=%d", afterModel)
			}
		})
	}
}

func TestAfterModelObservesProviderAndValidationFailure(t *testing.T) {
	providerErr := errors.New("provider failure")
	for _, kind := range []string{"provider", "invalid-role", "tool-results", "complete-with-tools", "empty-tools", "missing-id", "duplicate-id", "output-limit-missing-id", "output-limit-duplicate-id", "refusal-missing-id", "blocked-duplicate-id", "unknown-stop"} {
		t.Run(kind, func(t *testing.T) {
			var seen error
			after := 0
			s := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) {
				r := completion("invalid-output")
				switch kind {
				case "provider":
					return model.Response{}, providerErr
				case "invalid-role":
					{
						input := r.Message.Input()
						input.Role = model.User
						r.Message = model.NewMessage(input)
					}
				case "tool-results":
					{
						input := r.Message.Input()
						input.ToolResults = []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: "illegal"})}
						r.Message = model.NewMessage(input)
					}
					{
						input := r.Message.Input()
						input.Replay = model.NewReplay("test", "test", "endpoint", []model.JSON{model.NewJSON([]byte(`{}`))})
						r.Message = model.NewMessage(input)
					}
				case "complete-with-tools":
					{
						input := r.Message.Input()
						input.ToolCalls = []model.ToolCall{call("one", "noop")}
						r.Message = model.NewMessage(input)
					}
				case "empty-tools":
					r.StopReason = model.ToolCalls
				case "missing-id":
					r = batch(call("", "noop"))
				case "duplicate-id":
					r = batch(call("same", "noop"), call("same", "noop"))
				case "output-limit-missing-id", "refusal-missing-id":
					r = batch(call("", "noop"))
					{
						input := r.Message.Input()
						input.Replay = model.NewReplay("test", "test", "endpoint", []model.JSON{model.NewJSON([]byte(`{}`))})
						r.Message = model.NewMessage(input)
					}
					r.StopReason = model.OutputLimit
					if kind == "refusal-missing-id" {
						r.StopReason = model.Refusal
					}
				case "output-limit-duplicate-id", "blocked-duplicate-id":
					r = batch(call("same", "noop"), call("same", "noop"))
					{
						input := r.Message.Input()
						input.Replay = model.NewReplay("test", "test", "endpoint", []model.JSON{model.NewJSON([]byte(`{}`))})
						r.Message = model.NewMessage(input)
					}
					r.StopReason = model.OutputLimit
					if kind == "blocked-duplicate-id" {
						r.StopReason = model.Blocked
					}
				case "unknown-stop":
					r.StopReason = "unknown"
				}
				return r, nil
			})}, Callbacks: sdk.AgentCallbacks{AfterModel: []sdk.AfterModelCallback{func(c sdk.ModelResultContext) {
				after++
				seen = c.Err
				if !c.Invoked {
					t.Error("not invoked")
				}
			}}}})
			task, err := sdk.StartTaskForTest(s, "go")
			if err != nil {
				t.Fatal(err)
			}
			_, err = task.Wait(t.Context())
			want := providerErr
			if kind != "provider" {
				want = sdk.ErrInvalidResponse
			}
			if after != 1 || !errors.Is(seen, want) || !errors.Is(err, want) {
				t.Fatalf("after=%d observed=%v task=%v", after, seen, err)
			}
			if history := s.History(); history.Len() != 1 || history.At(0).Role() != model.User {
				t.Fatalf("invalid output retained: %+v", history)
			}
		})
	}
}

func TestAfterTaskJoinsAndFreezesOutcome(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var status sdk.TaskStatus
	s := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) { return completion("done"), nil })}, Callbacks: sdk.AgentCallbacks{AfterTask: []sdk.AfterTaskCallback{func(c sdk.TaskResultContext) { status = c.Status; close(entered); <-release }}}})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	task, err := sdk.StartTaskForTest(s, "go")
	if err != nil {
		t.Fatal(err)
	}
	awaitSignal(t, entered, "after task")
	task.Cancel()
	select {
	case <-task.Done():
		t.Fatal("completed before observer")
	default:
	}
	close(release)
	result, err := task.Wait(t.Context())
	if err != nil || result.Text != "done" || status != sdk.TaskCompleted || task.Status() != status {
		t.Fatalf("result=%+v err=%v observed=%s stored=%s", result, err, status, task.Status())
	}
}

func TestToolLifecycleGateAndOwnedArguments(t *testing.T) {
	for _, mode := range []string{"success", "denied", "invalid", "unknown", "panic"} {
		t.Run(mode, func(t *testing.T) {
			before, after, executed, calls := 0, 0, 0, 0
			specTool := tooltest.Fixture{Spec: tool.Definition{Name: "echo", Parameters: map[string]any{"type": "object", "properties": map[string]any{"text": map[string]any{"type": "string"}}, "required": []string{"text"}, "additionalProperties": false}, OutputSchema: tool.TextSchema()}, Fn: func(_ tool.Context, args json.RawMessage) (json.RawMessage, error) {
				executed++
				if string(args) != `{"text":"original"}` {
					t.Errorf("arguments mutated %s", args)
				}
				if mode == "panic" {
					panic("private panic")
				}
				return tool.Text("original"), nil
			}}
			callbacks := sdk.AgentCallbacks{BeforeTool: []sdk.BeforeToolCallback{func(c sdk.ToolCallContext) error {
				before++
				c.Arguments[0] = '!'
				if mode == "denied" {
					return errors.New("policy denied")
				}
				return nil
			}}, AfterTool: []sdk.AfterToolCallback{func(c sdk.ToolResultContext) {
				after++
				if c.Invoked != (mode != "denied") {
					t.Errorf("invoked=%v", c.Invoked)
				}
				if (c.Err != nil) != (mode != "success") {
					t.Errorf("error=%v", c.Err)
				}
				if len(c.Result.Data) > 0 {
					c.Result.Data[0] = '!'
				}
			}}}
			s := mustSession(t, sdk.Agent{Tools: []tool.Tool{specTool}, Callbacks: callbacks, Parameters: agentctx.AgentParameters{Model: modelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
				calls++
				if calls == 1 {
					args := json.RawMessage(`{"text":"original"}`)
					if mode == "invalid" {
						args = json.RawMessage(`{"text":3}`)
					}
					return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "echo-call", Name: func() string {
						if mode == "unknown" {
							return "missing"
						}
						return "echo"
					}(), Arguments: args})}}), StopReason: model.ToolCalls}, nil
				}
				got := r.Messages().At(r.Messages().Len() - 1).ToolResults().At(0)
				if (got.HasError()) != (mode != "success") {
					t.Errorf("tool result %+v", got)
				}
				if mode == "success" && got.Data().String() != string(tool.Text("original")) {
					t.Errorf("mutated result %s", got.Data())
				}
				return completion("done"), nil
			})}})
			task, err := sdk.StartTaskForTest(s, "go")
			if err != nil {
				t.Fatal(err)
			}
			if _, err = task.Wait(t.Context()); err != nil {
				t.Fatal(err)
			}
			expected := 1
			if mode == "invalid" || mode == "unknown" {
				expected = 0
			}
			if before != expected || after != expected {
				t.Fatalf("hooks %d/%d", before, after)
			}
			wantExec := 1
			if mode == "invalid" || mode == "unknown" || mode == "denied" {
				wantExec = 0
			}
			if calls != 2 {
				t.Fatalf("model calls=%d", calls)
			}
			if executed != wantExec {
				t.Fatalf("executed=%d", executed)
			}
		})
	}
}

func TestToolLifecycleCallbacksRemainConcurrent(t *testing.T) {
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	var calls atomic.Int32
	s := mustSession(t, sdk.Agent{Tools: []tool.Tool{tooltest.Fixture{Spec: spec("noop"), Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) { return tool.Text("ok"), nil }}}, Callbacks: sdk.AgentCallbacks{BeforeTool: []sdk.BeforeToolCallback{func(c sdk.ToolCallContext) error {
		entered <- struct{}{}
		select {
		case <-release:
			return nil
		case <-c.Done():
			return c.Err()
		}
	}}}, Parameters: agentctx.AgentParameters{MaxConcurrentTools: 2, Model: modelFunc(func(context.Context, model.Request) (model.Response, error) {
		if calls.Add(1) == 1 {
			return batch(call("one", "noop"), call("two", "noop")), nil
		}
		return completion("done"), nil
	})}})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	task, err := sdk.StartTaskForTest(s, "go")
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("callbacks serialized")
		}
	}
	close(release)
	if _, err = task.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestModelAndTaskCallbackPairsSurviveUpdate(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var turns atomic.Int32
	var modelAfter, taskAfter []string
	oldTask := []sdk.AfterTaskCallback{func(sdk.TaskResultContext) { taskAfter = append(taskAfter, "old") }}
	oldModel := []sdk.AfterModelCallback{func(sdk.ModelResultContext) { modelAfter = append(modelAfter, "old") }}
	s := mustSession(t, sdk.Agent{Tools: []tool.Tool{tooltest.Fixture{Spec: spec("noop"), Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) { return tool.Text("ok"), nil }}}, Callbacks: sdk.AgentCallbacks{AfterTask: oldTask, AfterModel: oldModel}, Parameters: agentctx.AgentParameters{Model: modelFunc(func(c context.Context, _ model.Request) (model.Response, error) {
		if turns.Add(1) == 1 {
			close(entered)
			select {
			case <-release:
			case <-c.Done():
				return model.Response{}, c.Err()
			}
			return batch(call("one", "noop")), nil
		}
		return completion("done"), nil
	})}})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	task, err := sdk.StartTaskForTest(s, "go")
	if err != nil {
		t.Fatal(err)
	}
	awaitSignal(t, entered, "model call")
	nextTask := []sdk.AfterTaskCallback{func(sdk.TaskResultContext) { taskAfter = append(taskAfter, "next") }}
	nextModel := []sdk.AfterModelCallback{func(sdk.ModelResultContext) { modelAfter = append(modelAfter, "next") }}
	patch := sdk.AgentUpdate{Callbacks: sdk.AgentCallbacksUpdate{AfterTask: &nextTask, AfterModel: &nextModel}}
	op, err := s.Submit(t.Context(), sdk.Operation{Update: &patch, Urgency: messaging.Urgent})
	if err != nil {
		t.Fatal(err)
	}
	close(release)
	if _, err = task.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err = op.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(modelAfter, []string{"old", "next"}) || !reflect.DeepEqual(taskAfter, []string{"old"}) {
		t.Fatalf("model=%v task=%v", modelAfter, taskAfter)
	}
	task, err = sdk.StartTaskForTest(s, "next")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = task.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(taskAfter, []string{"old", "next"}) {
		t.Fatalf("task=%v", taskAfter)
	}
}

func TestAfterToolFreezesFailureBeforeLateCancellation(t *testing.T) {
	failure := errors.New("tool failure")
	entered, release := make(chan struct{}), make(chan struct{})
	implementation, err := tool.WithExecution(tooltest.Fixture{Spec: spec("fail"), Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) { return tool.Text("partial"), failure }}, tool.ExecutionOptions{Mode: tool.BackgroundOnly})
	if err != nil {
		t.Fatal(err)
	}
	s := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) { return completion("observed"), nil })}, Tools: []tool.Tool{implementation}, Callbacks: sdk.AgentCallbacks{AfterTool: []sdk.AfterToolCallback{func(c sdk.ToolResultContext) {
		if !errors.Is(c.Err, failure) {
			t.Errorf("observed=%v", c.Err)
		}
		close(entered)
		<-release
	}}}})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	handle, err := s.StartTool("fail", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	awaitSignal(t, entered, "after tool")
	handle.Cancel()
	select {
	case <-handle.Done():
		t.Fatal("done before callback")
	default:
	}
	close(release)
	_, err = handle.Wait(t.Context())
	if !errors.Is(err, failure) || handle.Status() != work.Failed {
		t.Fatalf("error=%v status=%s", err, handle.Status())
	}
}
