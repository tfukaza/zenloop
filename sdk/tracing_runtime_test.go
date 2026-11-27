package sdk_test

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/internal/tooltest"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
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
	task, err := sdk.StartTaskForTest(session, "launch")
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
