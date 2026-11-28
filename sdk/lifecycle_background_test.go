package sdk_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/tool/tooltest"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/work"
)

func TestBackgroundToolCallbacksJoinActualExecution(t *testing.T) {
	for _, source := range []string{"model", "direct-after-only"} {
		t.Run(source, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			executing := make(chan work.Handle, 1)
			releaseExecution, releaseAfter := make(chan struct{}), make(chan struct{})
			defer func() {
				for _, gate := range []chan struct{}{releaseExecution, releaseAfter} {
					select {
					case <-gate:
					default:
						close(gate)
					}
				}
			}()
			afterEntered := make(chan sdk.ToolResultContext, 1)
			var beforeCount, afterCount, modelCalls atomic.Int32
			wrapped, err := tool.WithExecution(tooltest.Fixture{Spec: spec("hold"), Fn: func(c tool.Context, args json.RawMessage) (json.RawMessage, error) {
				if string(args) != `{}` {
					t.Errorf("execution arguments = %s", args)
				}
				items := c.Work.List()
				if len(items) != 1 {
					t.Errorf("registered background work = %+v", items)
					return nil, context.Canceled
				}
				handle, ok := c.Work.Lookup(items[0].ID)
				if !ok {
					t.Error("registered background work has no handle")
					return nil, context.Canceled
				}
				executing <- handle
				select {
				case <-releaseExecution:
					return tool.Text("original"), nil
				case <-c.Done():
					return nil, c.Err()
				}
			}}, tool.ExecutionOptions{Mode: tool.ModelChoice})
			if err != nil {
				t.Fatal(err)
			}
			callbacks := sdk.AgentCallbacks{AfterTool: []sdk.AfterToolCallback{func(c sdk.ToolResultContext) {
				afterCount.Add(1)
				afterEntered <- c
				select {
				case <-releaseAfter:
				case <-c.Done():
				}
				if len(c.Result.Data) > 0 {
					c.Result.Data[0] = '!'
				}
			}}}
			if source == "model" {
				callbacks.BeforeTool = []sdk.BeforeToolCallback{func(c sdk.ToolCallContext) error {
					beforeCount.Add(1)
					if string(c.Arguments) != `{}` {
						t.Errorf("hook received scheduling arguments: %s", c.Arguments)
					}
					return nil
				}}
			}
			s := mustSession(t, sdk.Agent{Tools: []tool.Tool{wrapped}, Callbacks: callbacks, Parameters: agentctx.AgentParameters{Model: modelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
				n := modelCalls.Add(1)
				if source == "model" && n == 1 {
					return batch(model.NewToolCall(model.ToolCallInput{ID: "background-call", Name: "hold", Arguments: json.RawMessage(`{"background":true}`)})), nil
				}
				if source == "model" && n == 2 {
					return completion("launched"), nil
				}
				wantCalls := int32(1)
				if source == "model" {
					wantCalls = 3
				}
				if n != wantCalls {
					t.Errorf("unexpected model call %d", n)
				}
				found := false
				for _, message := range r.Messages().All() {
					if strings.Contains(message.Text(), "<background-result") && strings.Contains(message.Text(), "original") {
						found = true
					}
				}
				if !found {
					t.Errorf("missing original completion: %+v", r.Messages())
				}
				return completion("ack"), nil
			})}})
			var taskID string
			if source == "model" {
				task, err := sdk.StartTaskForTest(s, "launch")
				if err != nil {
					t.Fatal(err)
				}
				taskID = task.ID()
				if _, err := task.Wait(ctx); err != nil {
					t.Fatal(err)
				}
			} else if _, err := s.StartTool("hold", json.RawMessage(`{}`)); err != nil {
				t.Fatal(err)
			}
			var handle work.Handle
			select {
			case handle = <-executing:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if afterCount.Load() != 0 {
				t.Fatal("AfterTool ran at background admission")
			}
			close(releaseExecution)
			var outcome sdk.ToolResultContext
			select {
			case outcome = <-afterEntered:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if !outcome.Invoked || outcome.Err != nil || outcome.WorkID != handle.ID() || outcome.TaskID != taskID || outcome.CallID == "" || outcome.ToolName != "hold" || string(outcome.Result.Data) != string(tool.Text("original")) {
				t.Fatalf("outcome = %+v", outcome)
			}
			if outcome.CallID != handle.ID() {
				t.Fatalf("model call identity = %q", outcome.CallID)
			}
			select {
			case <-handle.Done():
				t.Fatal("background handle completed before AfterTool returned")
			default:
			}
			close(releaseAfter)
			value, err := handle.(*sdk.ToolRun).Wait(ctx)
			if err != nil || string(value.Data) != string(tool.Text("original")) {
				t.Fatalf("retained result = %v, error = %v", value, err)
			}
			if err := s.WaitIdle(ctx); err != nil {
				t.Fatal(err)
			}
			wantBefore := int32(0)
			if source == "model" {
				wantBefore = 1
			}
			if beforeCount.Load() != wantBefore || afterCount.Load() != 1 {
				t.Fatalf("callbacks before=%d after=%d", beforeCount.Load(), afterCount.Load())
			}
		})
	}
}

func TestToolCallbackUpdatesPreserveInFlightPair(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	entered, release := make(chan struct{}), make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	var executions atomic.Int32
	events := make(chan string, 6)
	wrapped, err := tool.WithExecution(tooltest.Fixture{Spec: spec("work"), Fn: func(c tool.Context, _ json.RawMessage) (json.RawMessage, error) {
		if executions.Add(1) == 1 {
			close(entered)
			select {
			case <-release:
			case <-c.Done():
				return nil, c.Err()
			}
		}
		return tool.Text("done"), nil
	}}, tool.ExecutionOptions{Mode: tool.BackgroundOnly})
	if err != nil {
		t.Fatal(err)
	}
	s := mustSession(t, sdk.Agent{Tools: []tool.Tool{wrapped}, Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) {
		return completion("ack"), nil
	})}, Callbacks: sdk.AgentCallbacks{
		BeforeTool: []sdk.BeforeToolCallback{func(sdk.ToolCallContext) error { events <- "old-before"; return nil }},
		AfterTool:  []sdk.AfterToolCallback{func(sdk.ToolResultContext) { events <- "old-after" }},
	}})
	first, err := s.StartTool("work", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	awaitSignal(t, entered, "original tool execution")
	before := []sdk.BeforeToolCallback{func(sdk.ToolCallContext) error { events <- "new-before"; return nil }}
	after := []sdk.AfterToolCallback{func(sdk.ToolResultContext) { events <- "new-after" }}
	if err := waitUpdate(s, ctx, sdk.AgentUpdate{Callbacks: sdk.AgentCallbacksUpdate{BeforeTool: &before, AfterTool: &after}}); err != nil {
		t.Fatal(err)
	}
	close(release)
	if _, err := first.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		if i == 1 {
			before, after = nil, nil
			if err := waitUpdate(s, ctx, sdk.AgentUpdate{Callbacks: sdk.AgentCallbacksUpdate{BeforeTool: &before, AfterTool: &after}}); err != nil {
				t.Fatal(err)
			}
		}
		handle, err := s.StartTool("work", json.RawMessage(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := handle.Wait(ctx); err != nil {
			t.Fatal(err)
		}
		if err := s.WaitIdle(ctx); err != nil {
			t.Fatal(err)
		}
	}
	close(events)
	var observed []string
	for event := range events {
		observed = append(observed, event)
	}
	if want := []string{"old-before", "old-after", "new-before", "new-after"}; !reflect.DeepEqual(observed, want) || executions.Load() != 3 {
		t.Fatalf("callbacks = %v, executions = %d", observed, executions.Load())
	}
}

func TestConfigureRejectsTaskAndDeliveryCallbackPatches(t *testing.T) {
	for _, clear := range []bool{false, true} {
		configure := sdk.ConfigureCallback(func(sdk.ConfigurationContext) (sdk.AgentUpdate, error) { return sdk.AgentUpdate{}, nil })
		beforeTask := []sdk.BeforeTaskCallback{func(sdk.TaskContext) error { return nil }}
		afterTask := []sdk.AfterTaskCallback{func(sdk.TaskResultContext) {}}
		beforeDelivery := []sdk.BeforeDeliveryCallback{func(sdk.DeliveryContext) error { return nil }}
		afterDelivery := []sdk.AfterDeliveryCallback{func(sdk.DeliveryResultContext) {}}
		shouldDeliver := sdk.ShouldDeliverCallback(func(sdk.DeliveryContext) (bool, error) { return true, nil })
		shouldWake := sdk.ShouldWakeCallback(func(sdk.DeliveryContext) (bool, error) { return true, nil })
		formatDelivery := sdk.FormatDeliveryCallback(func(sdk.DeliveryContext) (string, error) { return "formatted", nil })
		operation := "replace"
		if clear {
			operation = "clear"
			configure, beforeTask, afterTask = nil, nil, nil
			beforeDelivery, afterDelivery, shouldDeliver, shouldWake, formatDelivery = nil, nil, nil, nil, nil
		}
		cases := []struct {
			name  string
			patch sdk.AgentCallbacksUpdate
		}{
			{"Configure", sdk.AgentCallbacksUpdate{Configure: &configure}},
			{"BeforeTask", sdk.AgentCallbacksUpdate{BeforeTask: &beforeTask}},
			{"AfterTask", sdk.AgentCallbacksUpdate{AfterTask: &afterTask}},
			{"BeforeDelivery", sdk.AgentCallbacksUpdate{BeforeDelivery: &beforeDelivery}},
			{"AfterDelivery", sdk.AgentCallbacksUpdate{AfterDelivery: &afterDelivery}},
			{"ShouldDeliver", sdk.AgentCallbacksUpdate{ShouldDeliver: &shouldDeliver}},
			{"ShouldWake", sdk.AgentCallbacksUpdate{ShouldWake: &shouldWake}},
			{"FormatDelivery", sdk.AgentCallbacksUpdate{FormatDelivery: &formatDelivery}},
		}
		for _, tc := range cases {
			t.Run(operation+"/"+tc.name, func(t *testing.T) {
				var generates, configured atomic.Int32
				s := mustSession(t, sdk.Agent{Name: "original", Parameters: agentctx.AgentParameters{SystemPrompt: "original prompt", Model: modelFunc(func(context.Context, model.Request) (model.Response, error) {
					generates.Add(1)
					return completion("unexpected"), nil
				})}, Callbacks: sdk.AgentCallbacks{Configure: func(sdk.ConfigurationContext) (sdk.AgentUpdate, error) {
					configured.Add(1)
					name, prompt := "must not publish", "must not publish"
					return sdk.AgentUpdate{Name: &name, Parameters: sdk.AgentParametersUpdate{SystemPrompt: &prompt}, Callbacks: tc.patch}, nil
				}}})
				task, err := sdk.StartTaskForTest(s, "go")
				if err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				if _, err := task.Wait(ctx); err == nil || errors.Is(err, context.DeadlineExceeded) || task.Status() != sdk.TaskFailed {
					t.Fatalf("Configure patch error = %v; want rejected %s", err, tc.name)
				}
				definition := s.Definition()
				if generates.Load() != 0 || configured.Load() != 1 || definition.Name != "original" || definition.Parameters.SystemPrompt != "original prompt" || definition.Callbacks.Configure == nil {
					t.Fatalf("invalid patch altered baseline or generated: definition=%+v configured=%d generated=%d", definition, configured.Load(), generates.Load())
				}
			})
		}
	}
}
