package sdk_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/tool/tooltest"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"

	"github.com/tfukaza/zenloop/sdk/internal/integration/testkit"
)

func resultSchema() map[string]any {
	return map[string]any{"type": "object", "properties": map[string]any{"answer": map[string]any{"type": "integer"}}, "required": []string{"answer"}, "additionalProperties": false}
}
func submission(id, args string) model.Response {
	r := testkit.Batch(model.NewToolCall(model.ToolCallInput{ID: id, Name: "submit_result", Arguments: json.RawMessage(args)}))
	r.Usage = model.Usage{InputTokens: 3, OutputTokens: 2, TotalTokens: 5}
	return r
}
func resultTool(req model.Request) *model.ToolDefinition {
	for i := range req.Tools().All() {
		if req.Tools().At(i).Name() == "submit_result" {
			definition := req.Tools().At(i)
			return &definition
		}
	}
	return nil
}

func TestStructuredResultCompletesAndReplays(t *testing.T) {
	const want = `{"answer":9007199254740993}`
	native := model.NewReplay("test", "test", "endpoint", []model.JSON{model.NewJSON([]byte(`{}`))})
	calls, hooks, starts, ends := 0, 0, 0, 0
	schema := resultSchema()
	dir := t.TempDir()
	m := testkit.ModelFunc(func(_ context.Context, req model.Request) (model.Response, error) {
		calls++
		spec := resultTool(req)
		var parameters struct{ Type string }
		if spec != nil {
			if err := spec.Parameters().Decode(&parameters); err != nil {
				return model.Response{}, err
			}
		}
		if spec == nil || parameters.Type != "object" || !testkit.RuntimeTextIn(req, "submit_result") {
			return model.Response{}, errors.New("missing result tool or guidance")
		}
		schemaJSON, err := json.Marshal(spec.Parameters())
		if err != nil || !strings.Contains(spec.Description(), string(schemaJSON)) {
			return model.Response{}, errors.New("result description does not show the advertised schema")
		}
		if calls == 2 {
			history := testkit.ConversationMessages(req)
			if len(history) != 4 || history[1].Replay().Equal(native) == false || history[1].ToolCalls().At(0).Arguments().String() != `{ "answer": 9007199254740993 }` || history[2].ToolResults().Len() != 1 || history[2].ToolResults().At(0).CallID() != history[1].ToolCalls().At(0).ID() || history[1].ToolCalls().At(0).ProviderID() != "result-1" || history[2].ToolResults().At(0).HasError() {
				return model.Response{}, fmt.Errorf("lost submission replay: %+v", req.Messages())
			}
		} else if calls != 1 {
			return model.Response{}, errors.New("unexpected extra inference")
		}
		r := submission(fmt.Sprintf("result-%d", calls), `{ "answer": 9007199254740993 }`)
		messageInput := r.Message.Input()
		messageInput.Replay = native
		r.Message = model.NewMessage(messageInput)
		return r, nil
	})
	s, err := sdk.NewSession(t.Context(), &sdk.Agent{OutputSchema: schema, Parameters: agentctx.AgentParameters{Model: m, MaxModelCalls: 1}, Callbacks: sdk.AgentCallbacks{
		ReviewTaskResult: func(c sdk.TaskReviewContext) (sdk.TaskReviewDecision, error) {
			hooks++
			if string(c.Result.Output) != want || c.Result.Text != want || c.Result.StopReason != model.Complete || c.Result.ToolCalls != 1 || c.Messages.At(c.Messages.Len()-1).Role() != model.Tool {
				t.Errorf("bad completion candidate: %+v", c)
			}
			c.Result.Output[0] = '!'
			return sdk.TaskReviewDecision{}, nil
		},
	}}, testkit.WithTraceConfig(sdk.SessionConfig{TranscriptDir: dir}, testkit.TraceEvents(t, []func(testkit.TraceObservation){func(c testkit.TraceObservation) {
		if c.Event.Kind == "tool_start" {
			starts++
		}
		if c.Event.Kind == "tool_end" {
			ends++
		}
	}})))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	schema["required"] = []string{"mutated"}
	schema["properties"].(map[string]any)["answer"].(map[string]any)["type"] = "string"
	snapshot := s.Definition()
	snapshot.OutputSchema["required"] = []string{"also_mutated"}
	snapshot.OutputSchema["properties"].(map[string]any)["answer"].(map[string]any)["type"] = "string"
	for i := 0; i < 2; i++ {
		task, err := startTask(s, "question")
		if err != nil {
			t.Fatal(err)
		}
		r, err := task.Wait(t.Context())
		if err != nil || string(r.Output) != want || r.Text != want || r.ModelCalls != 1 || r.ToolCalls != 1 || r.Usage.TotalTokens != 5 || r.StopReason != model.Complete {
			t.Fatalf("result=%+v err=%v", r, err)
		}
		r.Output[0] = '!'
		again, err := task.Wait(t.Context())
		if err != nil || string(again.Output) != want {
			t.Fatalf("wait mutation leaked: %+v %v", again, err)
		}
	}
	if calls != 2 || hooks != 2 || starts != 2 || ends != 2 {
		t.Fatalf("calls/hooks/events=%d/%d/%d/%d", calls, hooks, starts, ends)
	}
	data, err := os.ReadFile(filepath.Join(dir, s.ID(), s.ID()+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "submit_result") || !strings.Contains(string(data), "9007199254740993") || !strings.Contains(string(data), "tool_results") {
		t.Fatalf("missing submission transcript: %s", data)
	}
}

func TestStructuredResultCorrections(t *testing.T) {
	for _, tc := range []struct {
		name       string
		first      model.Response
		toolErrors int
	}{
		{"plain text", testkit.Completion(`{"answer":1}`), 0},
		{"missing required", submission("bad", `{}`), 1},
		{"wrong type", submission("bad", `{"answer":"one"}`), 1},
		{"malformed", submission("bad", `{"answer":`), 1},
		{"mixed tools", testkit.Batch(testkit.Call("ordinary", "side_effect"), model.NewToolCall(model.ToolCallInput{ID: "bad", Name: "submit_result", Arguments: json.RawMessage(`{"answer":1}`)})), 2},
		{"multiple submissions", testkit.Batch(model.NewToolCall(model.ToolCallInput{ID: "bad1", Name: "submit_result", Arguments: json.RawMessage(`{"answer":1}`)}), model.NewToolCall(model.ToolCallInput{ID: "bad2", Name: "submit_result", Arguments: json.RawMessage(`{"answer":2}`)})), 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls, sideEffects, hooks, starts, ends := 0, 0, 0, 0, 0
			m := testkit.ModelFunc(func(_ context.Context, req model.Request) (model.Response, error) {
				calls++
				if calls == 1 {
					return tc.first, nil
				}
				if calls != 2 {
					return model.Response{}, errors.New("unexpected generation")
				}
				if tc.toolErrors > 0 {
					results := req.Messages().At(req.Messages().Len() - 1).ToolResults()
					if results.Len() != tc.toolErrors {
						return model.Response{}, fmt.Errorf("missing rejection results: %+v", results)
					}
					for i, r := range results.All() {
						if r.HasError() == false || r.CallID() != req.Messages().At(req.Messages().Len()-2).ToolCalls().At(i).ID() || req.Messages().At(req.Messages().Len()-2).ToolCalls().At(i).ProviderID() != tc.first.Message.ToolCalls().At(i).ID() {
							return model.Response{}, fmt.Errorf("invalid rejection result: %+v", r)
						}
					}
				} else if !testkit.RuntimeTextIn(req, "submit_result") {
					return model.Response{}, errors.New("missing correction guidance")
				}
				return submission("good", `{"answer":2}`), nil
			})
			s := testkit.MustSession(t, sdk.Agent{OutputSchema: resultSchema(), Parameters: agentctx.AgentParameters{Model: m, MaxModelCalls: 2}, Tools: []tool.Tool{tooltest.Fixture{Spec: testkit.Spec("side_effect"), Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) {
				sideEffects++
				return tool.Text("ran"), nil
			}}}, Callbacks: sdk.AgentCallbacks{ReviewTaskResult: func(c sdk.TaskReviewContext) (sdk.TaskReviewDecision, error) {
				hooks++
				if string(c.Result.Output) != `{"answer":2}` {
					t.Error("invalid proposal reached completion hook")
				}
				return sdk.TaskReviewDecision{}, nil
			}}}, testkit.TraceEvents(t, []func(testkit.TraceObservation){func(c testkit.TraceObservation) {
				if c.Event.Kind == "tool_start" {
					starts++
				}
				if c.Event.Kind == "tool_end" {
					ends++
				}
			}}))
			r, err := runSession(s, t.Context(), "start")
			if err != nil || string(r.Output) != `{"answer":2}` || calls != 2 || hooks != 1 || sideEffects != 0 || r.ToolCalls != tc.toolErrors+1 || starts != tc.toolErrors+1 || ends != starts {
				t.Fatalf("result=%+v err=%v calls=%d hooks=%d side effects=%d events=%d/%d", r, err, calls, hooks, sideEffects, starts, ends)
			}
		})
	}
}

func TestStructuredResultCompletionChecks(t *testing.T) {
	calls, hooks := 0, 0
	var s *sdk.Session
	m := testkit.ModelFunc(func(_ context.Context, req model.Request) (model.Response, error) {
		calls++
		if calls == 2 && !testkit.RuntimeTextIn(req, "revise the answer") {
			return model.Response{}, errors.New("missing completion feedback")
		}
		if calls == 3 && req.Messages().At(req.Messages().Len()-1).Text() != "new requirement" {
			return model.Response{}, errors.New("queued work missing")
		}
		if calls > 3 {
			return model.Response{}, errors.New("unexpected generation")
		}
		return submission(fmt.Sprint(calls), fmt.Sprintf(`{"answer":%d}`, calls)), nil
	})
	s = testkit.MustSession(t, sdk.Agent{OutputSchema: resultSchema(), Parameters: agentctx.AgentParameters{Model: m}, Callbacks: sdk.AgentCallbacks{ReviewTaskResult: func(c sdk.TaskReviewContext) (sdk.TaskReviewDecision, error) {
		hooks++
		if hooks == 1 {
			text := "revise the answer"
			return sdk.TaskReviewDecision{Continue: true, Feedback: text}, nil
		}
		if hooks == 2 {
			_, err := s.Submit(c, sdk.Operation{Input: &sdk.UserMessage{Text: "new requirement"}})
			return sdk.TaskReviewDecision{}, err
		}
		return sdk.TaskReviewDecision{}, nil
	}}})
	r, err := runSession(s, t.Context(), "start")
	if err != nil || string(r.Output) != `{"answer":3}` || calls != 3 || hooks != 3 {
		t.Fatalf("result=%+v err=%v calls=%d hooks=%d", r, err, calls, hooks)
	}
}

func TestStructuredResultFailuresPublishNoOutput(t *testing.T) {
	for _, tc := range []struct {
		name     string
		response model.Response
		want     error
	}{
		{"budget", submission("bad", `{}`), sdk.ErrModelCallLimit},
		{"plain budget", testkit.Completion("answer"), sdk.ErrModelCallLimit},
		{"truncated", model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "cut", Name: "submit_result", Arguments: json.RawMessage(`{"answer":1}`)})}}), StopReason: model.OutputLimit}, sdk.ErrOutputLimit},
		{"refusal", model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant}), StopReason: model.Refusal}, sdk.ErrRefusal},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := testkit.MustSession(t, sdk.Agent{OutputSchema: resultSchema(), Parameters: agentctx.AgentParameters{MaxModelCalls: 1, Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) { return tc.response, nil })}})
			r, err := runSession(s, t.Context(), "start")
			if !errors.Is(err, tc.want) || r.Output != nil || r.Text != "" {
				t.Fatalf("result=%+v err=%v", r, err)
			}
		})
	}
	sentinel := errors.New("completion hook failed")
	s := testkit.MustSession(t, sdk.Agent{OutputSchema: resultSchema(), Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) {
		return submission("ok", `{"answer":1}`), nil
	})}, Callbacks: sdk.AgentCallbacks{ReviewTaskResult: func(sdk.TaskReviewContext) (sdk.TaskReviewDecision, error) { return sdk.TaskReviewDecision{}, sentinel }}})
	r, err := runSession(s, t.Context(), "start")
	if !errors.Is(err, sentinel) || r.Output != nil || r.Text != "" {
		t.Fatalf("failed candidate published: %+v %v", r, err)
	}
}

func TestStructuredResultSchemaValidationAndUpdates(t *testing.T) {
	for _, schema := range []map[string]any{{}, {"type": "array"}, {"type": "object", "required": "invalid"}, {"type": "object", "$ref": "https://external.invalid/schema"}} {
		_, err := sdk.NewSession(t.Context(), &sdk.Agent{OutputSchema: schema, Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(nil)}}, sdk.SessionConfig{})
		if err == nil {
			t.Fatalf("invalid schema accepted: %+v", schema)
		}
	}
	if s, err := sdk.NewSession(t.Context(), &sdk.Agent{OutputSchema: resultSchema(), Tools: []tool.Tool{tooltest.Fixture{Spec: testkit.Spec("submit_result")}}, Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(nil)}}, sdk.SessionConfig{}); err == nil {
		_ = s.Close(context.Background())
		t.Fatal("reserved tool name accepted")
	}
	calls := 0
	s := testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(_ context.Context, req model.Request) (model.Response, error) {
		calls++
		if calls == 1 {
			if resultTool(req) != nil {
				return model.Response{}, errors.New("text mode has result tool")
			}
			return testkit.Completion("text"), nil
		}
		if calls == 2 {
			if resultTool(req) == nil {
				return model.Response{}, errors.New("update missing result tool")
			}
			return submission("ok", `{"answer":4}`), nil
		}
		if calls == 3 {
			if resultTool(req) != nil {
				return model.Response{}, errors.New("cleared schema still active")
			}
			return testkit.Completion("text again"), nil
		}
		return model.Response{}, errors.New("unexpected generation")
	})}})
	r, err := runSession(s, t.Context(), "first")
	if err != nil || r.Output != nil || r.Text != "text" {
		t.Fatalf("text result: %+v %v", r, err)
	}
	schema := resultSchema()
	op, err := s.Update(t.Context(), sdk.AgentUpdate{OutputSchema: &schema})
	if err != nil {
		t.Fatal(err)
	}
	schema["required"] = []string{"mutation"}
	schema["properties"].(map[string]any)["answer"].(map[string]any)["type"] = "string"
	err = op.Wait(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	task, err := startTask(s, "use new schema")
	if err != nil {
		t.Fatal(err)
	}
	r, err = task.Wait(t.Context())
	if err != nil || string(r.Output) != `{"answer":4}` {
		t.Fatalf("schema update: %+v %v", r, err)
	}
	badSchema := map[string]any{"type": "array"}
	if err := waitUpdate(s, t.Context(), sdk.AgentUpdate{OutputSchema: &badSchema}); err == nil {
		t.Fatal("invalid schema update accepted")
	}
	if s.Definition().OutputSchema["properties"].(map[string]any)["answer"].(map[string]any)["type"] != "integer" {
		t.Fatal("invalid update changed schema")
	}
	var cleared map[string]any
	op, err = s.Update(t.Context(), sdk.AgentUpdate{OutputSchema: &cleared})
	if err != nil {
		t.Fatal(err)
	}
	err = op.Wait(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	task, err = startTask(s, "use text output")
	if err != nil {
		t.Fatal(err)
	}
	r, err = task.Wait(t.Context())
	if err != nil || r.Output != nil || r.Text != "text again" {
		t.Fatalf("schema clear: %+v %v", r, err)
	}
}

func TestStructuredResultConfigureAndQueuedUpdate(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	calls, hooks := 0, 0
	nextSchema := map[string]any{"type": "object", "properties": map[string]any{"next": map[string]any{"type": "boolean"}}, "required": []string{"next"}}
	s := testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(c context.Context, req model.Request) (model.Response, error) {
		calls++
		spec := resultTool(req)
		if spec == nil {
			return model.Response{}, errors.New("missing result tool")
		}
		schemaJSON, err := json.Marshal(spec.Parameters())
		if err != nil || !strings.Contains(spec.Description(), string(schemaJSON)) {
			return model.Response{}, errors.New("description did not track the effective schema")
		}
		if calls == 1 {
			if resultTool(req) == nil {
				return model.Response{}, errors.New("Configure did not add schema")
			}
			close(entered)
			select {
			case <-release:
			case <-c.Done():
				return model.Response{}, c.Err()
			}
			return submission("old", `{"answer":1}`), nil
		}
		if calls != 2 || resultTool(req) == nil || !testkit.RuntimeTextIn(req, `key="result/submission"`) {
			return model.Response{}, errors.New("queued update lost")
		}
		return submission("new", `{"next":true}`), nil
	})}, Callbacks: sdk.AgentCallbacks{
		Configure: func(c sdk.ConfigurationContext) (sdk.AgentUpdate, error) {
			if c.ModelCall == 1 {
				schema := resultSchema()
				return sdk.AgentUpdate{OutputSchema: &schema}, nil
			}
			return sdk.AgentUpdate{}, nil
		},
		ReviewTaskResult: func(c sdk.TaskReviewContext) (sdk.TaskReviewDecision, error) {
			hooks++
			if string(c.Result.Output) != `{"next":true}` {
				t.Error("stale proposal reached hook")
			}
			return sdk.TaskReviewDecision{}, nil
		},
	}})
	task, err := startTask(s, "start")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(task.Cancel)
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	op, err := s.Update(ctx, sdk.AgentUpdate{OutputSchema: &nextSchema})
	if err != nil {
		t.Fatal(err)
	}
	nextSchema["required"] = []string{"caller_mutation"}
	nextSchema["properties"].(map[string]any)["next"].(map[string]any)["type"] = "string"
	close(release)
	r, err := task.Wait(ctx)
	if err != nil || string(r.Output) != `{"next":true}` || calls != 2 || hooks != 1 {
		t.Fatalf("result=%+v err=%v calls=%d hooks=%d", r, err, calls, hooks)
	}
	if err := op.Wait(ctx); err != nil || s.CurrentRunForTest() != task {
		t.Fatalf("update task=%v err=%v", s.CurrentRunForTest(), err)
	}
}

func TestStructuredResultCancellationDoesNotPublishProposal(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	entered := make(chan struct{})
	s := testkit.MustSession(t, sdk.Agent{OutputSchema: resultSchema(), Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) {
		return submission("candidate", `{"answer":1}`), nil
	})}, Callbacks: sdk.AgentCallbacks{ReviewTaskResult: func(c sdk.TaskReviewContext) (sdk.TaskReviewDecision, error) {
		close(entered)
		<-c.Done()
		return sdk.TaskReviewDecision{}, c.Err()
	}}})
	task, err := startTask(s, "start")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(task.Cancel)
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	task.Cancel()
	r, err := task.Wait(t.Context())
	if !errors.Is(err, context.Canceled) || r.Output != nil || r.Text != "" {
		t.Fatalf("canceled proposal published: %+v %v", r, err)
	}
}

func TestStructuredSubagentCompletionDelivery(t *testing.T) {
	child := &sdk.Agent{Name: "worker", Description: "Returns a structured result", OutputSchema: resultSchema(), Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(_ context.Context, req model.Request) (model.Response, error) {
		if resultTool(req) == nil {
			return model.Response{}, errors.New("child schema missing")
		}
		return submission("child", `{"answer":12}`), nil
	})}}
	calls := 0
	s := testkit.MustSession(t, sdk.Agent{Subagents: []*sdk.Agent{child}, Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(_ context.Context, req model.Request) (model.Response, error) {
		calls++
		if calls != 1 || !strings.Contains(html.UnescapeString(testkit.HistoryText(req.Messages())), `{"answer":12}`) {
			return model.Response{}, fmt.Errorf("missing structured child completion: %+v", req.Messages())
		}
		return testkit.Completion("received"), nil
	})}})
	// The host starts the child, then starts the parent after recording its answer.
	children, err := s.PrepareChildren(sdk.SpawnRequest{Name: "worker", Instruction: "work"})
	if err != nil {
		t.Fatal(err)
	}
	if err := children[0].Start(""); err != nil {
		t.Fatal(err)
	}
	task := children[0].CurrentRunForTest()
	r, err := task.Wait(t.Context())
	if err != nil || string(r.Output) != `{"answer":12}` {
		t.Fatalf("child: %+v %v", r, err)
	}
	if err := s.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := s.Start("collect"); err != nil {
		t.Fatal(err)
	}
	if err := s.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	var tasks []*sdk.TestRun
	for _, candidate := range sdk.RunSlotForTest(s) {
		if candidate.AgentID() == s.ID() {
			tasks = append(tasks, candidate)
		}
	}
	if len(tasks) != 1 {
		t.Fatalf("root completion tasks: %d", len(tasks))
	}
	r, err = tasks[0].Wait(t.Context())
	if err != nil || r.Text != "received" || r.Output != nil {
		t.Fatalf("parent: %+v %v", r, err)
	}
}

func TestStructuredConcurrentAgentsKeepIndependentResults(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	entered, release := make(chan struct{}, 2), make(chan struct{})
	shared := testkit.ModelFunc(func(c context.Context, req model.Request) (model.Response, error) {
		entered <- struct{}{}
		select {
		case <-release:
		case <-c.Done():
			return model.Response{}, c.Err()
		}
		value := req.Messages().At(0).Text()
		if value != "11" && value != "22" {
			return model.Response{}, fmt.Errorf("unexpected child input: %s", value)
		}
		return submission("result", `{"answer":`+value+`}`), nil
	})
	child := &sdk.Agent{Name: "worker", Description: "Independent worker", OutputSchema: resultSchema(), Parameters: agentctx.AgentParameters{Model: shared, MaxModelCalls: 1}}
	s := testkit.MustSession(t, sdk.Agent{Subagents: []*sdk.Agent{child}, Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) {
		return testkit.Completion("received"), nil
	})}})
	var tasks []*sdk.TestRun
	for _, text := range []string{"11", "22"} {
		_, task := assignChild(t, s, "worker", text)
		tasks = append(tasks, task)
		t.Cleanup(task.Cancel)
	}
	for range 2 {
		select {
		case <-entered:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	close(release)
	for i, task := range tasks {
		r, err := task.Wait(ctx)
		want := []string{`{"answer":11}`, `{"answer":22}`}[i]
		if err != nil || string(r.Output) != want {
			t.Fatalf("child %d: %+v %v", i, r, err)
		}
	}
}

func TestStructuredAgentCanUseOrdinaryTools(t *testing.T) {
	calls, executions := 0, 0
	m := testkit.ModelFunc(func(_ context.Context, req model.Request) (model.Response, error) {
		calls++
		if calls == 1 {
			if resultTool(req) == nil {
				return model.Response{}, errors.New("missing submission tool")
			}
			return testkit.Batch(testkit.Call("read", "inspect")), nil
		}
		history := testkit.ConversationMessages(req)
		if calls != 2 || len(history) != 3 || history[2].ToolResults().Len() != 1 || history[2].ToolResults().At(0).HasError() || testkit.ResultText(history[2].ToolResults().At(0)) != "inspected" {
			return model.Response{}, fmt.Errorf("ordinary tool result missing: %+v", req.Messages())
		}
		return submission("done", `{"answer":8}`), nil
	})
	s := testkit.MustSession(t, sdk.Agent{OutputSchema: resultSchema(), Parameters: agentctx.AgentParameters{Model: m, MaxModelCalls: 2}, Tools: []tool.Tool{tooltest.Fixture{Spec: testkit.Spec("inspect"), Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) {
		executions++
		return tool.Text("inspected"), nil
	}}}})
	r, err := runSession(s, t.Context(), "inspect")
	if err != nil || string(r.Output) != `{"answer":8}` || calls != 2 || executions != 1 || r.ToolCalls != 2 {
		t.Fatalf("result=%+v err=%v calls=%d executions=%d", r, err, calls, executions)
	}
}
