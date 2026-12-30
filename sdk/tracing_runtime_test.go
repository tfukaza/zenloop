package sdk_test

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"
	"github.com/tfukaza/zenloop/sdk/tracing"
)

type runtimeTraceRecorder struct {
	tracing.ProcessorBase
	mu           sync.Mutex
	starts, ends []tracing.SpanSnapshot
	events       []tracing.Event
	order        []string
	traceEnds    int
	shutdowns    atomic.Int32
}

func (r *runtimeTraceRecorder) OnSpanStart(_ context.Context, s tracing.SpanSnapshot) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.starts = append(r.starts, s)
}
func (r *runtimeTraceRecorder) OnSpanEnd(_ context.Context, s tracing.SpanSnapshot) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ends = append(r.ends, s)
	r.order = append(r.order, s.Kind)
}
func (r *runtimeTraceRecorder) OnEvent(_ context.Context, e tracing.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, e)
}
func (r *runtimeTraceRecorder) OnTraceEnd(context.Context, tracing.TraceSnapshot) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.traceEnds++
	r.order = append(r.order, "trace")
}
func (r *runtimeTraceRecorder) Shutdown(context.Context) error { r.shutdowns.Add(1); return nil }

func TestTracingRuntimeBackgroundOutlivesTaskAndJoinsBeforeTraceEnd(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	records := new(runtimeTraceRecorder)
	provider, err := tracing.NewProvider(tracing.Config{Processors: []tracing.Processor{records}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 3*time.Second)
		defer stop()
		if err := provider.Shutdown(cleanup); err != nil {
			t.Error(err)
		}
	})
	entered := make(chan tracing.SpanContext, 1)
	stopped := make(chan struct{})
	background, err := tool.WithExecution(tooltest.Fixture{Spec: spec("traced_background"), Fn: func(c tool.Context, _ json.RawMessage) (json.RawMessage, error) {
		entered <- tracing.Context(c.Context)
		<-c.Done()
		close(stopped)
		return nil, c.Err()
	}}, tool.ExecutionOptions{Mode: tool.BackgroundOnly})
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	modelContexts := make(chan tracing.SpanContext, 2)
	agent := &sdk.Agent{Tools: []tool.Tool{background}, Parameters: agentctx.AgentParameters{Model: modelFunc(func(c context.Context, r model.Request) (model.Response, error) {
		select {
		case modelContexts <- tracing.Context(c):
		default:
			return model.Response{}, fmt.Errorf("unexpected extra model context")
		}
		switch calls.Add(1) {
		case 1:
			if r.Messages().Len() != 1 || r.Tools().Len() != 1 {
				return model.Response{}, fmt.Errorf("unexpected first request")
			}
			return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{call("launch", "traced_background")}}), StopReason: model.ToolCalls}, nil
		case 2:
			return completion("launched"), nil
		default:
			return model.Response{}, fmt.Errorf("unexpected model invocation")
		}
	})}}
	session, err := sdk.NewSession(ctx, agent, sdk.SessionConfig{Tracing: provider, WorkingDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 3*time.Second)
		defer stop()
		if err := session.Close(cleanup); err != nil {
			t.Error(err)
		}
	})
	task, err := startTask(session, "launch")
	if err != nil {
		t.Fatal(err)
	}
	var toolContext tracing.SpanContext
	select {
	case toolContext = <-entered:
	case <-ctx.Done():
		t.Fatal("background tool did not enter", ctx.Err())
	}
	result, err := task.Wait(ctx)
	if err != nil || result.Text != "launched" {
		t.Fatalf("task result=%+v error=%v", result, err)
	}
	records.mu.Lock()
	var taskSpan tracing.SpanSnapshot
	for _, s := range records.ends {
		if s.Kind == "task" {
			taskSpan = s
		}
		if s.Kind == "tool" || s.Kind == "tool_execution" {
			t.Error("background tool span ended before tool completion")
		}
	}
	beforeClose := records.traceEnds
	records.mu.Unlock()
	if duration, ok := taskSpan.Measurements["task.queue.duration"]; !ok || duration < 0 {
		t.Fatalf("missing task scheduling delay: %#v", taskSpan.Measurements)
	}
	if taskSpan.Context.TraceID == "" || taskSpan.Context.SpanID == "" {
		t.Fatal("task did not export native identity")
	}
	if beforeClose != 0 {
		t.Fatal("session trace ended with task")
	}
	if toolContext.TraceID != taskSpan.Context.TraceID || toolContext.SpanID == "" || toolContext.SpanID == taskSpan.Context.SpanID {
		t.Fatalf("background tool missing distinct correlated span: %+v", toolContext)
	}
	for range 2 {
		select {
		case c := <-modelContexts:
			if c.TraceID != taskSpan.Context.TraceID || c.SpanID == "" || c.SpanID == taskSpan.Context.SpanID {
				t.Errorf("model missing distinct correlated span: %+v", c)
			}
		case <-ctx.Done():
			t.Fatal("missing model context")
		}
	}
	select {
	case <-stopped:
		t.Fatal("task completion canceled background tool")
	default:
	}
	if err := session.Close(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-stopped:
	default:
		t.Fatal("Close returned before background tool exited")
	}
	records.mu.Lock()
	defer records.mu.Unlock()
	tools, executions, models, tasks := 0, 0, 0, 0
	var toolCall, execution tracing.SpanSnapshot
	for _, s := range records.ends {
		switch s.Kind {
		case "tool":
			tools++
			toolCall = s
			if s.Parent != taskSpan.Context {
				t.Errorf("wrong background parent: %+v", s)
			}
		case "tool_execution":
			executions++
			execution = s
			if s.Context != toolContext {
				t.Errorf("implementation context differs from execution span: %+v", s)
			}
		case "model":
			models++
			if s.Parent.SpanID != taskSpan.Context.SpanID {
				t.Errorf("wrong model parent: %+v", s)
			}
		case "task":
			tasks++
		}
	}
	if tools != 1 || executions != 1 || models != 2 || tasks != 1 || records.traceEnds != 1 {
		t.Errorf("ends tools=%d executions=%d models=%d tasks=%d traces=%d", tools, executions, models, tasks, records.traceEnds)
	}
	if execution.Parent != toolCall.Context || execution.Context == toolCall.Context {
		t.Errorf("execution is not a distinct child of tool call: call=%+v execution=%+v", toolCall, execution)
	}
	if len(records.order) == 0 || records.order[len(records.order)-1] != "trace" {
		t.Errorf("trace ended before descendants: %v", records.order)
	}
	if records.shutdowns.Load() != 0 {
		t.Fatal("session shut down borrowed provider")
	}
}

func TestToolQueueDelayEndsBeforeExecution(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	defer once.Do(func() { close(release) })
	queued := make(chan tracing.Event, 2)
	var firstQueuePublished atomic.Bool
	provider := traceEvents(t, []func(traceObservation){func(c traceObservation) {
		if c.Event.Kind == "tool.queued" {
			if c.Event.Attributes["tool"] == "first" {
				firstQueuePublished.Store(true)
			}
			select {
			case queued <- c.Event:
			default:
				t.Error("extra queue event")
			}
		}
	}})
	var calls atomic.Int32
	s := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{MaxConcurrentTools: 1, Model: modelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		switch calls.Add(1) {
		case 1:
			return batch(call("one", "first"), call("two", "second")), nil
		case 2:
			results := r.Messages().At(r.Messages().Len() - 1).ToolResults()
			if results.Len() != 2 || results.At(0).Name() != "first" || results.At(1).Name() != "second" {
				return model.Response{}, fmt.Errorf("results lost declaration order")
			}
			return completion("done"), nil
		default:
			return model.Response{}, fmt.Errorf("unexpected model call")
		}
	})}, Tools: []tool.Tool{
		tooltest.Fixture{Spec: spec("first"), Fn: func(c tool.Context, _ json.RawMessage) (json.RawMessage, error) {
			if !firstQueuePublished.Load() {
				t.Error("handler entered before its queue observation")
			}
			close(entered)
			select {
			case <-release:
				return tool.Text("first"), nil
			case <-c.Done():
				return nil, c.Err()
			}
		}},
		tooltest.Fixture{Spec: spec("second"), Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) { return tool.Text("second"), nil }},
	}}, provider)
	task, err := startTask(s, "run both")
	if err != nil {
		t.Fatal(err)
	}
	var first, second tracing.Event
	select {
	case first = <-queued:
	case <-ctx.Done():
		t.Fatal("first queue event missing")
	}
	awaitSignal(t, entered, "first execution")
	select {
	case <-queued:
		t.Fatal("second queue ended while first occupied the only worker")
	default:
	}
	once.Do(func() { close(release) })
	select {
	case second = <-queued:
	case <-ctx.Done():
		t.Fatal("second queue event missing")
	}
	if _, err := task.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	for i, e := range []tracing.Event{first, second} {
		value, ok := e.Measurements["tool.queue.duration"]
		if !ok || value < 0 || e.Attributes["task_id"] != task.ID() || e.Attributes["agent_id"] != s.ID() || e.Attributes["call_id"] == "" || e.Attributes["tool"] != []string{"first", "second"}[i] || e.Context.SpanID == "" {
			t.Fatalf("queue record=%#v", e)
		}
	}
	if second.Measurements["tool.queue.duration"] < first.Measurements["tool.queue.duration"] {
		t.Fatal("later dequeue reported less elapsed queue time")
	}
}

type terminalObserver struct {
	tracing.ProcessorBase
	end func(tracing.SpanSnapshot)
}

func (p terminalObserver) OnSpanEnd(_ context.Context, s tracing.SpanSnapshot) { p.end(s) }

func TestChildCompletionJoinsNativeTerminalCallbacks(t *testing.T) {
	for _, operation := range []string{"close", "delete"} {
		t.Run(operation, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			entered, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			defer once.Do(func() { close(release) })
			childID := ""
			provider, err := tracing.NewProvider(tracing.Config{Processors: []tracing.Processor{terminalObserver{end: func(s tracing.SpanSnapshot) {
				if s.Kind == "session" && s.Name == childID {
					close(entered)
					<-release
				}
			}}}})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })
			root := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) { return completion("unused"), nil })}, Subagents: []*sdk.Agent{{Name: "child", Description: "prepared child", Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) { return completion("unused"), nil })}}}}, provider)
			children, err := root.Spawn(sdk.SpawnRequest{Name: "child", Instruction: "prepared"})
			if err != nil {
				t.Fatal(err)
			}
			child := children[0]
			childID = child.ID()
			done := make(chan error, 1)
			go func() {
				if operation == "close" {
					done <- child.Close(ctx)
				} else {
					done <- child.Delete(ctx)
				}
			}()
			awaitSignal(t, entered, "terminal callback entry")
			select {
			case <-child.Done():
				t.Fatal("child published completion while native terminal callback was blocked")
			default:
			}
			once.Do(func() { close(release) })
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-ctx.Done():
				t.Fatal("child cleanup did not complete")
			}
			select {
			case <-child.Done():
			default:
				t.Fatal("cleanup returned before Done")
			}
		})
	}
}

func TestRejectedToolCallsEmitOneNativeRejectionWithoutExecution(t *testing.T) {
	for _, scenario := range []string{"unknown model tool", "invalid model arguments", "unknown host tool"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			records := new(runtimeTraceRecorder)
			provider, err := tracing.NewProvider(tracing.Config{Processors: []tracing.Processor{records}})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })
			var calls, executed atomic.Int32
			requested := "missing"
			arguments := json.RawMessage(`{}`)
			if scenario == "invalid model arguments" {
				requested = "known"
				arguments = json.RawMessage(`{"unexpected":true}`)
			}
			definition := spec("known")
			definition.Parameters["additionalProperties"] = false
			s := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
				switch calls.Add(1) {
				case 1:
					return batch(model.NewToolCall(model.ToolCallInput{ID: "rejected", Name: requested, Arguments: arguments})), nil
				case 2:
					results := r.Messages().At(r.Messages().Len() - 1).ToolResults()
					if results.Len() != 1 || !results.At(0).HasError() {
						return model.Response{}, fmt.Errorf("rejected invocation missing tool error feedback")
					}
					return completion("recovered"), nil
				default:
					return model.Response{}, fmt.Errorf("unexpected model call")
				}
			})}, Tools: []tool.Tool{tooltest.Fixture{Spec: definition, Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) {
				executed.Add(1)
				return tool.Text("unexpected"), nil
			}}}}, provider)
			stage := "prepare"
			if scenario == "unknown host tool" {
				stage = "host"
				if _, err := s.StartTool(requested, arguments); err == nil {
					t.Fatal("unknown host tool accepted")
				}
				if calls.Load() != 0 {
					t.Fatal("host rejection invoked model")
				}
			} else {
				task, err := startTask(s, "invoke rejected tool")
				if err != nil {
					t.Fatal(err)
				}
				if result, err := task.Wait(ctx); err != nil || result.Text != "recovered" || calls.Load() != 2 {
					t.Fatalf("result=%#v error=%v model calls=%d", result, err, calls.Load())
				}
			}
			if executed.Load() != 0 {
				t.Fatal("rejected invocation reached handler")
			}
			records.mu.Lock()
			defer records.mu.Unlock()
			rejected := 0
			for _, event := range records.events {
				if event.Kind != "tool.rejected" {
					continue
				}
				rejected++
				if stage == "prepare" && (event.Attributes["task_id"] == "" || event.Attributes["call_id"] == "") {
					t.Error("model rejection missing task/call identity")
				}
				if event.Attributes["stage"] != stage || event.Attributes["outcome"] != "error" || event.Attributes["tool"] != requested || event.Attributes["agent_id"] != s.ID() {
					t.Errorf("rejection=%#v", event)
				}
			}
			if rejected != 1 {
				t.Fatalf("rejection events=%d", rejected)
			}
			for _, span := range records.starts {
				if span.Kind == "tool_execution" {
					t.Fatal("rejected invocation started execution span")
				}
			}
		})
	}
}
