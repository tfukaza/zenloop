package sdk_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"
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
			if c.Status != work.Completed || c.Err != nil || c.Result.Text != "answer" {
				t.Errorf("outcome: %+v", c)
			}
			c.Result.Text = "changed"
			*c.Result.Usage.ReasoningTokens = 888
		}},
	}})
	task, err := startTask(s, "question")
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
			task, err := startTask(s, "go")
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
			task, err := startTask(s, "go")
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
	var status work.Status
	s := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) { return completion("done"), nil })}, Callbacks: sdk.AgentCallbacks{AfterTask: []sdk.AfterTaskCallback{func(c sdk.TaskResultContext) { status = c.Status; close(entered); <-release }}}})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	task, err := startTask(s, "go")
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
	if err != nil || result.Text != "done" || status != work.Completed || task.Status() != status {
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
			task, err := startTask(s, "go")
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
	task, err := startTask(s, "go")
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
	task, err := startTask(s, "go")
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
	task, err = startTask(s, "next")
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

func TestHookListsOrderAndObserverIsolation(t *testing.T) {
	var order []string
	callbacks := sdk.AgentCallbacks{
		BeforeTask: []sdk.BeforeTaskCallback{
			func(c sdk.TaskContext) error {
				order = append(order, "task-before-1")
				c.Agent.Name = "mutated"
				return nil
			},
			func(c sdk.TaskContext) error {
				order = append(order, "task-before-2")
				if c.Agent.Name != "original" {
					t.Error("task observer shared agent")
				}
				return nil
			},
		},
		AfterModel: []sdk.AfterModelCallback{
			func(c sdk.ModelResultContext) {
				order = append(order, "model-after-1")
				*c.Response.Usage.ReasoningTokens = 99
				c.Response.Metadata.PromptCacheDiagnostics[0] = '!'
				c.Agent.Session.WorkingDir = "mutated"
			},
			func(c sdk.ModelResultContext) {
				order = append(order, "model-after-2")
				if *c.Response.Usage.ReasoningTokens != 7 || string(c.Response.Metadata.PromptCacheDiagnostics) != `{}` || c.Agent.Session.WorkingDir == "mutated" {
					t.Error("model observers shared payload")
				}
			},
		},
		AfterTask: []sdk.AfterTaskCallback{
			func(c sdk.TaskResultContext) {
				order = append(order, "task-after-1")
				*c.Result.Usage.ReasoningTokens = 88
				c.Agent.Name = "mutated"
			},
			func(c sdk.TaskResultContext) {
				order = append(order, "task-after-2")
				if *c.Result.Usage.ReasoningTokens != 7 || c.Agent.Name != "original" {
					t.Error("task observers shared payload")
				}
			},
		},
	}
	s := mustSession(t, sdk.Agent{Name: "original", Callbacks: callbacks, Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) {
		order = append(order, "model")
		r := completion("done")
		r.Usage.ReasoningTokens = new(int64(7))
		r.Metadata.PromptCacheDiagnostics = json.RawMessage(`{}`)
		return r, nil
	})}})
	task, err := startTask(s, "go")
	if err != nil {
		t.Fatal(err)
	}
	result, err := task.Wait(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if result.Text != "done" || *result.Usage.ReasoningTokens != 7 {
		t.Fatalf("result mutated: %+v", result)
	}

	want := []string{"task-before-1", "task-before-2", "model", "model-after-1", "model-after-2", "task-after-1", "task-after-2"}
	if !reflect.DeepEqual(order, want) {
		t.Fatalf("order=%v, want %v", order, want)
	}
}

func TestHookListsToolGateAndSnapshots(t *testing.T) {
	denied := errors.New("denied")
	for _, reject := range []bool{false, true} {
		t.Run(map[bool]string{false: "success", true: "reject"}[reject], func(t *testing.T) {
			var order []string
			calls := 0
			s := mustSession(t, sdk.Agent{Name: "original", Tools: []tool.Tool{tooltest.Fixture{Spec: spec("noop"), Fn: func(_ tool.Context, args json.RawMessage) (json.RawMessage, error) {
				order = append(order, "execute")
				if string(args) != `{}` {
					t.Error("before hook changed actual arguments")
				}
				return tool.Text("original"), nil
			}}}, Callbacks: sdk.AgentCallbacks{
				BeforeTool: []sdk.BeforeToolCallback{
					func(c sdk.ToolCallContext) error {
						order = append(order, "before-1")
						c.Arguments[0] = '!'
						c.Agent.Name = "mutated"
						return nil
					},
					func(c sdk.ToolCallContext) error {
						order = append(order, "before-2")
						if string(c.Arguments) != `{}` || c.Agent.Name != "original" {
							t.Error("before hooks shared payload")
						}
						if reject {
							return denied
						}
						return nil
					},
					func(sdk.ToolCallContext) error { order = append(order, "before-3"); return nil },
				},
				AfterTool: []sdk.AfterToolCallback{
					func(c sdk.ToolResultContext) {
						order = append(order, "after-1")
						c.Arguments[0] = '!'
						if len(c.Result.Data) > 0 {
							c.Result.Data[0] = '!'
						}
						c.Agent.Name = "mutated"
					},
					func(c sdk.ToolResultContext) {
						order = append(order, "after-2")
						if string(c.Arguments) != `{}` || c.Agent.Name != "original" || c.Invoked == reject || errors.Is(c.Err, denied) != reject {
							t.Errorf("incorrect outcome: %+v", c)
						}
						if !reject && string(c.Result.Data) != string(tool.Text("original")) {
							t.Error("after hooks shared result")
						}
					},
				},
			}, Parameters: agentctx.AgentParameters{Model: modelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
				calls++
				if calls == 1 {
					return batch(call("one", "noop")), nil
				}
				if calls != 2 {
					t.Error("unexpected model call")
				}
				got := r.Messages().At(r.Messages().Len() - 1).ToolResults().At(0)
				if got.HasError() != reject {
					t.Errorf("tool result error=%v", got.HasError())
				}
				return completion("done"), nil
			})}})
			task, err := startTask(s, "go")
			if err != nil {
				t.Fatal(err)
			}
			if _, err = task.Wait(t.Context()); err != nil {
				t.Fatal(err)
			}
			want := []string{"before-1", "before-2", "before-3", "execute", "after-1", "after-2"}
			if reject {
				want = []string{"before-1", "before-2", "after-1", "after-2"}
			}
			if !reflect.DeepEqual(order, want) {
				t.Fatalf("order=%v, want %v", order, want)
			}
		})
	}
}

func TestHookListsOwnershipAndReplacement(t *testing.T) {
	var observed []string
	old := []sdk.AfterTaskCallback{func(sdk.TaskResultContext) { observed = append(observed, "old") }}
	s := mustSession(t, sdk.Agent{Callbacks: sdk.AgentCallbacks{AfterTask: old}, Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) { return completion("done"), nil })}})
	old[0] = func(sdk.TaskResultContext) { t.Error("source slice retained") }
	snapshot := s.Definition()
	snapshot.Callbacks.AfterTask[0] = func(sdk.TaskResultContext) { t.Error("definition slice exposed") }
	run := func() {
		t.Helper()
		task, err := startTask(s, "go")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = task.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	update := func(p sdk.AgentCallbacksUpdate) {
		t.Helper()
		op, err := s.Update(t.Context(), sdk.AgentUpdate{Callbacks: p})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = op.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	run()
	update(sdk.AgentCallbacksUpdate{})
	run()
	next := []sdk.AfterTaskCallback{func(sdk.TaskResultContext) { observed = append(observed, "new-1") }, func(sdk.TaskResultContext) { observed = append(observed, "new-2") }}
	update(sdk.AgentCallbacksUpdate{AfterTask: &next})
	next[0] = func(sdk.TaskResultContext) { t.Error("update slice retained") }
	run()
	empty := []sdk.AfterTaskCallback{}
	update(sdk.AgentCallbacksUpdate{AfterTask: &empty})
	run()
	want := []string{"old", "old", "new-1", "new-2"}
	if !reflect.DeepEqual(observed, want) {
		t.Fatalf("observed=%v, want %v", observed, want)
	}
}

func TestHookListsRejectNilEntries(t *testing.T) {
	cases := []struct {
		name      string
		callbacks sdk.AgentCallbacks
	}{
		{name: "before-task", callbacks: sdk.AgentCallbacks{BeforeTask: []sdk.BeforeTaskCallback{nil}}},
		{name: "after-task", callbacks: sdk.AgentCallbacks{AfterTask: []sdk.AfterTaskCallback{nil}}},
		{name: "before-model", callbacks: sdk.AgentCallbacks{BeforeModel: []sdk.BeforeModelCallback{nil}}},
		{name: "after-model", callbacks: sdk.AgentCallbacks{AfterModel: []sdk.AfterModelCallback{nil}}},
		{name: "before-tool", callbacks: sdk.AgentCallbacks{BeforeTool: []sdk.BeforeToolCallback{nil}}},
		{name: "after-tool", callbacks: sdk.AgentCallbacks{AfterTool: []sdk.AfterToolCallback{nil}}},
		{name: "before-delivery", callbacks: sdk.AgentCallbacks{BeforeDelivery: []sdk.BeforeDeliveryCallback{nil}}},
		{name: "after-delivery", callbacks: sdk.AgentCallbacks{AfterDelivery: []sdk.AfterDeliveryCallback{nil}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := modelFunc(func(context.Context, model.Request) (model.Response, error) { return completion("done"), nil })
			for _, nested := range []bool{false, true} {
				root := sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}, Callbacks: tc.callbacks}
				if nested {
					root.Callbacks = sdk.AgentCallbacks{}
					root.Subagents = []*sdk.Agent{{Name: "child", Description: "child", Parameters: agentctx.AgentParameters{Model: m}, Callbacks: tc.callbacks}}
				}
				s, err := sdk.NewSession(t.Context(), &root, sdk.SessionConfig{})
				if err == nil {
					_ = s.Close(context.Background())
					t.Errorf("nil entry accepted (nested=%v)", nested)
				}
			}
			s := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}})
			c := tc.callbacks
			p := sdk.AgentCallbacksUpdate{}
			switch tc.name {
			case "before-task":
				p.BeforeTask = &c.BeforeTask
			case "after-task":
				p.AfterTask = &c.AfterTask
			case "before-model":
				p.BeforeModel = &c.BeforeModel
			case "after-model":
				p.AfterModel = &c.AfterModel
			case "before-tool":
				p.BeforeTool = &c.BeforeTool
			case "after-tool":
				p.AfterTool = &c.AfterTool
			case "before-delivery":
				p.BeforeDelivery = &c.BeforeDelivery
			case "after-delivery":
				p.AfterDelivery = &c.AfterDelivery
			}
			op, err := s.Update(t.Context(), sdk.AgentUpdate{Callbacks: p})
			if err == nil {
				_, err = op.Wait(t.Context())
			}
			if err == nil {
				t.Error("nil update entry accepted")
			}
			task, err := startTask(s, "still valid")
			if err != nil {
				t.Fatal(err)
			}
			if _, err = task.Wait(t.Context()); err != nil {
				t.Fatalf("invalid update damaged agent: %v", err)
			}
		})
	}
}

func TestHookListsDeliveryGateAndObserverIsolation(t *testing.T) {
	denied := errors.New("delivery denied")
	for _, reject := range []bool{false, true} {
		name := "success"
		if reject {
			name = "reject"
		}
		t.Run(name, func(t *testing.T) {
			ctx := deliveryContext(t)
			broker := lifecycleBroker(t)
			sender := deliverySender(t, broker)
			var order []string
			checkSnapshot := func(c sdk.DeliveryContext) {
				t.Helper()
				if len(c.Messages) != 1 || c.Messages[0].Body != "original" || c.Agent.Name != "recipient" || c.Agent.Session.WorkingDir == "mutated" {
					t.Errorf("delivery callbacks shared payload: %+v", c)
				}
			}
			callbacks := sdk.AgentCallbacks{
				BeforeDelivery: []sdk.BeforeDeliveryCallback{
					func(c sdk.DeliveryContext) error {
						order = append(order, "before-1")
						c.Messages[0].Body = "mutated"
						c.Agent.Name = "mutated"
						c.Agent.Session.WorkingDir = "mutated"
						return nil
					},
					func(c sdk.DeliveryContext) error {
						order = append(order, "before-2")
						checkSnapshot(c)
						if reject {
							return denied
						}
						return nil
					},
					func(sdk.DeliveryContext) error { order = append(order, "before-3"); return nil },
				},
				AfterDelivery: []sdk.AfterDeliveryCallback{
					func(c sdk.DeliveryResultContext) {
						order = append(order, "after-1")
						checkSnapshot(c.DeliveryContext)
						c.Messages[0].Body = "mutated"
						c.Agent.Name = "mutated"
						c.Agent.Session.WorkingDir = "mutated"
					},
					func(c sdk.DeliveryResultContext) {
						order = append(order, "after-2")
						checkSnapshot(c.DeliveryContext)
						wantDisposition, wantSaved := sdk.DeliveryDelivered, 1
						if reject {
							wantDisposition, wantSaved = sdk.DeliveryFailed, 0
						}
						if c.Disposition != wantDisposition || c.SavedMessages != wantSaved || errors.Is(c.Err, denied) != reject {
							t.Errorf("incorrect delivery outcome: %+v", c)
						}
					},
				},
			}
			s := newDeliverySession(t, &sdk.Agent{Name: "recipient", Callbacks: callbacks}, sdk.SessionConfig{Messaging: broker, Delivery: sdk.DeliveryConfig{DisableIdleWakeup: true}})
			receipt := publishDelivery(t, sender, s, "original", messaging.Normal)
			saved, err := s.DeliverPending(ctx)
			wantSaved, wantPending := 1, 0
			wantOrder := []string{"before-1", "before-2", "before-3", "after-1", "after-2"}
			if reject {
				wantSaved, wantPending = 0, 1
				wantOrder = []string{"before-1", "before-2", "after-1", "after-2"}
			}
			if saved != wantSaved || errors.Is(err, denied) != reject {
				t.Fatalf("saved=%d err=%v", saved, err)
			}
			if !reflect.DeepEqual(order, wantOrder) {
				t.Fatalf("order=%v, want %v", order, wantOrder)
			}
			pending, err := s.PeekMessages(ctx, messaging.ReadOptions{MaxMessages: 1, MaxBytes: 1024})
			if err != nil || len(pending) != wantPending {
				t.Fatalf("pending=%+v err=%v", pending, err)
			}
			history := s.History()
			if reject {
				if history.Len() != 0 || pending[0].Body != "original" {
					t.Fatal("rejected delivery changed history or pending message")
				}
			} else if history.Len() != 1 || history.At(0).Text() != deliveryText(receipt, sender, "original") {
				t.Fatalf("delivered history mutated: %+v", history)
			}
		})
	}
}

// BenchmarkLifecycleCallbacks compares unset hooks with no-op hooks on identical
// candidate paths. Use fixed iterations because completed task/work handles stay
// retained. Background measures tool hooks and completion draining; its only task
// and model invocation establish a stopped agent outside the timed loop.
func BenchmarkLifecycleCallbacks(b *testing.B) {
	for _, background := range []bool{false, true} {
		for _, enabled := range []bool{false, true} {
			path, hooks := "foreground", "unset"
			if background {
				path = "background"
			}
			if enabled {
				hooks = "noop"
			}
			b.Run(path+"/"+hooks, func(b *testing.B) {
				ctx, cancel := context.WithTimeout(b.Context(), 30*time.Second)
				defer cancel()
				callbacks := sdk.AgentCallbacks{}
				if enabled {
					callbacks = sdk.AgentCallbacks{
						BeforeTask: []sdk.BeforeTaskCallback{func(sdk.TaskContext) error { return nil }}, AfterTask: []sdk.AfterTaskCallback{func(sdk.TaskResultContext) {}},
						BeforeModel: []sdk.BeforeModelCallback{func(sdk.ModelRequestContext) error { return nil }}, AfterModel: []sdk.AfterModelCallback{func(sdk.ModelResultContext) {}},
						BeforeTool: []sdk.BeforeToolCallback{func(sdk.ToolCallContext) error { return nil }}, AfterTool: []sdk.AfterToolCallback{func(sdk.ToolResultContext) {}},
					}
				}
				var modelCalls, executions atomic.Int64
				entered := make(chan struct{})
				m := modelFunc(func(c context.Context, r model.Request) (model.Response, error) {
					n := modelCalls.Add(1)
					if background {
						if n != 1 {
							return model.Response{}, errors.New("stopped agent resumed")
						}
						close(entered)
						<-c.Done()
						return model.Response{}, c.Err()
					}
					if r.Messages().Len() == 0 {
						return model.Response{}, errors.New("empty request")
					}
					last := r.Messages().At(r.Messages().Len() - 1)
					switch last.Role() {
					case model.User:
						if last.Text() != "work" {
							return model.Response{}, fmt.Errorf("unexpected task: %q", last.Text())
						}
						return batch(call("call", "echo")), nil
					case model.Tool:
						if last.ToolResults().Len() != 1 || last.ToolResults().At(0).CallID() != r.Messages().At(r.Messages().Len()-2).ToolCalls().At(0).ID() || r.Messages().At(r.Messages().Len()-2).ToolCalls().At(0).ProviderID() != "call" || last.ToolResults().At(0).HasError() || last.ToolResults().At(0).Data().String() != `{"text":"ok"}` {
							return model.Response{}, errors.New("unexpected tool result")
						}
						return completion("done"), nil
					default:
						return model.Response{}, fmt.Errorf("unexpected request role %q", last.Role())
					}
				})
				var executable tool.Tool = tooltest.Fixture{Spec: spec("echo"), Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) {
					executions.Add(1)
					return json.RawMessage(`{"text":"ok"}`), nil
				}}
				if background {
					var err error
					executable, err = tool.WithExecution(executable, tool.ExecutionOptions{Mode: tool.BackgroundOnly})
					if err != nil {
						b.Fatal(err)
					}
				}
				s, err := sdk.NewSession(ctx, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}, Tools: []tool.Tool{executable}, Callbacks: callbacks}, sdk.SessionConfig{WorkingDir: b.TempDir()})
				if err != nil {
					b.Fatal(err)
				}
				b.Cleanup(func() { _ = s.Close(context.Background()) })
				if background {
					task, err := startTask(s, "hold")
					if err != nil {
						b.Fatal(err)
					}
					select {
					case <-entered:
					case <-ctx.Done():
						b.Fatal(ctx.Err())
					}
					task.Cancel()
					if _, err := task.Wait(ctx); !errors.Is(err, context.Canceled) {
						b.Fatalf("stop setup: %v", err)
					}
				}
				initialCalls := modelCalls.Load()
				b.ReportAllocs()
				b.ResetTimer()
				for b.Loop() {
					if background {
						run, err := s.StartTool("echo", json.RawMessage(`{}`))
						if err != nil {
							b.Fatal(err)
						}
						result, err := run.Wait(ctx)
						if err != nil || string(result.Data) != `{"text":"ok"}` {
							b.Fatalf("background result: %v %v", result, err)
						}
					} else {
						task, err := startTask(s, "work")
						if err != nil {
							b.Fatal(err)
						}
						result, err := task.Wait(ctx)
						if err != nil || result.Text != "done" {
							b.Fatalf("task result: %+v %v", result, err)
						}
					}
					if err := s.WaitIdle(ctx); err != nil {
						b.Fatal(err)
					}
					b.StopTimer()
					if err := s.EditContext(ctx, func(c sdk.ContextEditContext) error { return c.Editor.Replace(sdk.ContextWindow{}) }); err != nil {
						b.Fatal(err)
					}
					b.StartTimer()
				}
				expectedCalls := int64(2 * b.N)
				expectedTasks, expectedWork := b.N, 0
				if background {
					expectedCalls = 0
					expectedTasks = 1
					expectedWork = b.N
				}
				if modelCalls.Load()-initialCalls != expectedCalls || executions.Load() != int64(b.N) || len(s.Tasks()) != expectedTasks || len(s.Background()) != expectedWork {
					b.Fatalf("changed workload: model calls=%d tool executions=%d tasks=%d work=%d", modelCalls.Load()-initialCalls, executions.Load(), len(s.Tasks()), len(s.Background()))
				}
				b.ReportMetric(float64(expectedCalls)/float64(b.N), "model-calls/op")
				b.ReportMetric(float64(executions.Load())/float64(b.N), "tool-calls/op")
			})
		}
	}
}
