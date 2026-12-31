package observability_test

import (
	"context"
	"encoding/json"
	"errors"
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

	"github.com/tfukaza/zenloop/sdk/internal/integration/testkit"
)

func TestTracingRuntimeBackgroundOutlivesTaskAndJoinsBeforeTraceEnd(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	records := new(testkit.RuntimeTraceRecorder)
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
	background, err := tool.WithExecution(tooltest.Fixture{Spec: testkit.Spec("traced_background"), Fn: func(c tool.Context, _ json.RawMessage) (json.RawMessage, error) {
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
	agent := &sdk.Agent{Tools: []tool.Tool{background}, Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(c context.Context, r model.Request) (model.Response, error) {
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
			return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{testkit.Call("launch", "traced_background")}}), StopReason: model.ToolCalls}, nil
		case 2:
			return testkit.Completion("launched"), nil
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
	finished := make(chan sdk.TaskResultContext, 1)
	_, err = session.RegisterCallbacks(sdk.SessionCallbacks{
		AfterTask: []sdk.AfterTaskCallback{func(result sdk.TaskResultContext) { finished <- result }},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := session.Start("launch"); err != nil {
		t.Fatal(err)
	}
	var toolContext tracing.SpanContext
	select {
	case toolContext = <-entered:
	case <-ctx.Done():
		t.Fatal("background tool did not enter", ctx.Err())
	}
	var finishedTask sdk.TaskResultContext
	select {
	case finishedTask = <-finished:
		if finishedTask.Err != nil || finishedTask.Result.Text != "launched" {
			t.Fatalf("task result=%+v error=%v", finishedTask.Result, finishedTask.Err)
		}
	case <-ctx.Done():
		t.Fatal("task did not finish while the tool was running")
	}
	records.Mu.Lock()
	var taskSpan tracing.SpanSnapshot
	for _, s := range records.Ends {
		if s.Kind == "task" {
			taskSpan = s
		}
		if s.Kind == "tool" || s.Kind == "tool_execution" {
			t.Error("background tool span ended before tool completion")
		}
	}
	beforeClose := records.TraceEnds
	records.Mu.Unlock()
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
	records.Mu.Lock()
	defer records.Mu.Unlock()
	tools, executions, models, tasks := 0, 0, 0, 0
	var toolCall, execution tracing.SpanSnapshot
	for _, s := range records.Ends {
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
	if tools != 1 || executions != 1 || models != 2 || tasks != 1 || records.TraceEnds != 1 {
		t.Errorf("ends tools=%d executions=%d models=%d tasks=%d traces=%d", tools, executions, models, tasks, records.TraceEnds)
	}
	if execution.Parent != toolCall.Context || execution.Context == toolCall.Context {
		t.Errorf("execution is not a distinct child of tool call: call=%+v execution=%+v", toolCall, execution)
	}
	if len(records.Order) == 0 || records.Order[len(records.Order)-1] != "trace" {
		t.Errorf("trace ended before descendants: %v", records.Order)
	}
	if records.Shutdowns.Load() != 0 {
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
	taskStarted := make(chan string, 1)
	provider := testkit.TraceEvents(t, []func(testkit.TraceObservation){func(c testkit.TraceObservation) {
		if c.Event.Kind == tracing.EventTaskStart {
			taskStarted <- c.Event.Attributes["task_id"]
		}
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
	s := testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{MaxConcurrentTools: 1, Model: testkit.ModelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		switch calls.Add(1) {
		case 1:
			return testkit.Batch(testkit.Call("one", "first"), testkit.Call("two", "second")), nil
		case 2:
			results := r.Messages().At(r.Messages().Len() - 1).ToolResults()
			if results.Len() != 2 || results.At(0).Name() != "first" || results.At(1).Name() != "second" {
				return model.Response{}, fmt.Errorf("results lost declaration order")
			}
			return testkit.Completion("done"), nil
		default:
			return model.Response{}, fmt.Errorf("unexpected model call")
		}
	})}, Tools: []tool.Tool{
		tooltest.Fixture{Spec: testkit.Spec("first"), Fn: func(c tool.Context, _ json.RawMessage) (json.RawMessage, error) {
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
		tooltest.Fixture{Spec: testkit.Spec("second"), Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) { return tool.Text("second"), nil }},
	}}, provider)
	if err := s.Start("run both"); err != nil {
		t.Fatal(err)
	}
	var first, second tracing.Event
	select {
	case first = <-queued:
	case <-ctx.Done():
		t.Fatal("first queue event missing")
	}
	testkit.AwaitSignal(t, entered, "first execution")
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
	if _, err := s.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	var taskID string
	select {
	case taskID = <-taskStarted:
		if taskID == "" {
			t.Fatal("task start had no identity")
		}
	default:
		t.Fatal("missing task start tracing event")
	}
	for i, e := range []tracing.Event{first, second} {
		value, ok := e.Measurements["tool.queue.duration"]
		if !ok || value < 0 || e.Attributes["task_id"] != taskID || e.Attributes["agent_id"] != s.ID() || e.Attributes["call_id"] == "" || e.Attributes["tool"] != []string{"first", "second"}[i] || e.Context.SpanID == "" {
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
			root := testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) { return testkit.Completion("unused"), nil })}, Subagents: []*sdk.Agent{{Name: "child", Description: "prepared child", Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) { return testkit.Completion("unused"), nil })}}}}, provider)
			children, err := root.PrepareChildren(sdk.SpawnRequest{Name: "child", Instruction: "prepared"})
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
			testkit.AwaitSignal(t, entered, "terminal callback entry")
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
			records := new(testkit.RuntimeTraceRecorder)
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
			definition := testkit.Spec("known")
			definition.Parameters["additionalProperties"] = false
			s := testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
				switch calls.Add(1) {
				case 1:
					return testkit.Batch(model.NewToolCall(model.ToolCallInput{ID: "rejected", Name: requested, Arguments: arguments})), nil
				case 2:
					results := r.Messages().At(r.Messages().Len() - 1).ToolResults()
					if results.Len() != 1 || !results.At(0).HasError() {
						return model.Response{}, fmt.Errorf("rejected invocation missing tool error feedback")
					}
					return testkit.Completion("recovered"), nil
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
				if err := s.Start("invoke rejected tool"); err != nil {
					t.Fatal(err)
				}
				if result, err := s.Wait(ctx); err != nil || result.Text != "recovered" || calls.Load() != 2 {
					t.Fatalf("result=%#v error=%v model calls=%d", result, err, calls.Load())
				}
			}
			if executed.Load() != 0 {
				t.Fatal("rejected invocation reached handler")
			}
			records.Mu.Lock()
			defer records.Mu.Unlock()
			rejected := 0
			for _, event := range records.Events {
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
			for _, span := range records.Starts {
				if span.Kind == "tool_execution" {
					t.Fatal("rejected invocation started execution span")
				}
			}
		})
	}
}

func TestSessionTelemetryCountsOnlyItsOwnFinishedTasks(t *testing.T) {
	records := new(testkit.RuntimeTraceRecorder)
	provider, err := tracing.NewProvider(tracing.Config{Processors: []tracing.Processor{records}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var saved sdk.AgentCheckpoint
	entered := make(chan struct{})
	agent := &sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.NewScriptedModel(t, "root",
		testkit.Replies("first"), testkit.CallsTool("noop", map[string]any{}), testkit.Replies("second"),
		func(c context.Context, r model.Request) (model.Response, error) {
			close(entered)
			return testkit.BlocksUntilCanceled(c, r)
		})},
		Tools: []tool.Tool{tooltest.Fixture{Spec: testkit.Spec("noop"), Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) {
			return tool.Text("ok"), nil
		}}},
		Subagents: []*sdk.Agent{{Name: "worker", Description: "worker", Parameters: agentctx.AgentParameters{
			Model: testkit.NewScriptedModel(t, "worker", testkit.FailsWith(fmt.Errorf("generation failed"))),
		}}},
	}
	root := testkit.OpenSession(t, agent, sdk.SessionConfig{Tracing: provider, Checkpoint: func(c sdk.Checkpoint) error {
		if c.Agent != nil && c.Agent.ParentID == "" {
			saved = *c.Agent
		}
		return nil
	}})
	child := testkit.StartChild(t, root, "worker", "fail")
	if _, err := child.Wait(ctx); err == nil {
		t.Fatal("worker unexpectedly succeeded")
	}
	for _, input := range []string{"first", "second"} {
		if _, err := testkit.Run(root, ctx, input); err != nil {
			t.Fatal(err)
		}
	}
	if err := root.Start("cancel"); err != nil {
		t.Fatal(err)
	}
	testkit.AwaitSignal(t, entered, "third run entered the model")
	root.Stop()
	if _, err := root.Wait(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled run: %v", err)
	}
	if err := root.Close(ctx); err != nil {
		t.Fatal(err)
	}
	restored, err := sdk.RestoreSession(ctx, agent, sdk.SessionConfig{Tracing: provider}, sdk.RestoreState{Agents: []sdk.AgentCheckpoint{saved}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = restored.Close(context.Background()) })
	if err := restored.Close(ctx); err != nil {
		t.Fatal(err)
	}

	records.Mu.Lock()
	defer records.Mu.Unlock()
	var rootEnds, childEnds []tracing.SpanSnapshot
	for _, span := range records.Ends {
		if span.Kind != tracing.KindSession {
			continue
		}
		switch span.Name {
		case root.ID():
			rootEnds = append(rootEnds, span)
		case child.ID():
			childEnds = append(childEnds, span)
		}
	}
	if len(rootEnds) != 2 || len(childEnds) != 1 {
		t.Fatalf("session span counts: root=%d child=%d", len(rootEnds), len(childEnds))
	}
	if childEnds[0].Parent != rootEnds[0].Context {
		t.Fatal("child span lost its parent session")
	}
	for _, tc := range []struct {
		span                tracing.SpanSnapshot
		tasks, calls, tools float64
	}{
		{rootEnds[0], 3, 4, 1},
		{childEnds[0], 1, 1, 0},
		{rootEnds[1], 0, 0, 0},
	} {
		if m := tc.span.Measurements; m["tasks_finished"] != tc.tasks || m["model_calls"] != tc.calls || m["task_tool_calls"] != tc.tools {
			t.Errorf("%s lifetime measurements = %v; want %v tasks, %v model calls, and %v tool calls", tc.span.Name, m, tc.tasks, tc.calls, tc.tools)
		}
	}
}
