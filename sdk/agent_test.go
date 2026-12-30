package sdk_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/tfukaza/zenloop/sdk/tracing"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/tool/tooltest"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
)

type modelFunc func(context.Context, model.Request) (model.Response, error)

func (modelFunc) ModelID() string { return "test" }

func (f modelFunc) Generate(ctx context.Context, r model.Request) (model.Response, error) {
	return f(ctx, r)
}

// countingModel is a modelFunc that also reports input-token counts.
type countingModel struct {
	modelFunc
	count func(context.Context, model.Request) (model.TokenCount, error)
}

func (m countingModel) CountInputTokens(ctx context.Context, request model.Request) (model.TokenCount, error) {
	return m.count(ctx, request)
}

func completion(text string) model.Response {
	return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: text}), StopReason: model.Complete, Usage: model.Usage{InputTokens: 3, OutputTokens: 2, TotalTokens: 5}}
}

func batch(calls ...model.ToolCall) model.Response {
	return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "working", ToolCalls: calls}), StopReason: model.ToolCalls}
}

func call(id, name string) model.ToolCall {
	return model.NewToolCall(model.ToolCallInput{ID: id, Name: name, Arguments: json.RawMessage(`{}`)})
}

func spec(name string) tool.Definition {
	return tool.Definition{Name: name, Parameters: map[string]any{"type": "object", "properties": map[string]any{}}, OutputSchema: tool.TextSchema()}
}

// startTask starts a text assignment and returns its task.
func startTask(s *sdk.Session, instruction string) (*sdk.Task, error) {
	return s.StartInputTask(sdk.UserMessage{Text: instruction})
}

// openSession opens a session whose close is checked when the test ends.
func openSession(t *testing.T, root *sdk.Agent, cfg sdk.SessionConfig) *sdk.Session {
	t.Helper()
	s, err := sdk.NewSession(t.Context(), root, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := s.Close(ctx); err != nil {
			t.Errorf("close session: %v", err)
		}
	})
	return s
}

func mustSession(t *testing.T, cfg sdk.Agent, providers ...*tracing.Provider) *sdk.Session {
	t.Helper()
	config := sdk.SessionConfig{}
	if len(providers) > 0 {
		config.Tracing = providers[0]
	}
	a, err := sdk.NewSession(context.Background(), &cfg, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close(context.Background()) })
	return a
}

func TestConversationAndToolRecovery(t *testing.T) {
	native := model.NewReplay("test", "test", "endpoint", []model.JSON{model.NewJSON([]byte(`{}`))})
	step := 0
	m := modelFunc(func(ctx context.Context, r model.Request) (model.Response, error) {
		step++
		switch step {
		case 1:
			if !strings.Contains(r.SystemPrompt(), "<system-prompt>\nsystem\n</system-prompt>") || r.Messages().Len() != 1 || r.Tools().Len() != 1 {
				t.Errorf("initial request: %+v", r)
				return model.Response{}, errors.New("unexpected initial request")
			}
			bad := call("bad", "echo")
			badInput := bad.Input()
			badInput.Arguments = json.RawMessage(`[]`)
			bad = model.NewToolCall(badInput)
			resp := batch(call("ok", "echo"), call("unknown", "missing"), bad)
			messageInput := resp.Message.Input()
			messageInput.Replay = native
			resp.Message = model.NewMessage(messageInput)
			return resp, nil
		case 2:
			if r.Messages().Len() != 3 || r.Messages().At(1).Replay().Equal(native) == false {
				t.Error("history or native replay data lost")
				return model.Response{}, errors.New("missing replay history")
			}
			results := r.Messages().At(2).ToolResults()
			if results.Len() != 3 || resultText(results.At(0)) != "echo" || (results.At(0).HasError()) || (results.At(1).HasError() == false) || (results.At(2).HasError() == false) {
				t.Errorf("results: %+v", results)
				return model.Response{}, errors.New("unexpected tool results")
			}
			return batch(call("again", "echo")), nil
		case 3:
			return completion("first answer"), nil
		case 4:
			if r.Messages().Len() != 7 || r.Messages().At(5).Text() != "first answer" || r.Messages().At(6).Text() != "follow-up" {
				t.Errorf("follow-up lost history: %+v", r.Messages())
				return model.Response{}, errors.New("missing follow-up history")
			}
			return completion("second answer"), nil
		default:
			t.Error("unexpected model request")
			return model.Response{}, errors.New("unexpected model request")
		}
	})
	agent := mustSession(t, sdk.Agent{Tools: []tool.Tool{tooltest.Fixture{Spec: spec("echo"), Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) {
		return tool.Text("echo"), nil
	}}}, Callbacks: sdk.AgentCallbacks{SystemPrompt: sdk.StaticSystemPrompt("system")}, Parameters: agentctx.AgentParameters{Model: m}})
	session := agent
	first, err := runSession(session, context.Background(), "hello")
	if err != nil || first.Text != "first answer" || first.ModelCalls != 3 || first.ToolCalls != 4 || first.Usage.TotalTokens != 5 {
		t.Fatalf("first: %+v, %v", first, err)
	}
	second, err := runSession(session, context.Background(), "follow-up")
	if err != nil || second.Text != "second answer" || second.ModelCalls != 1 {
		t.Fatalf("second: %+v, %v", second, err)
	}
	snapshot := session.History()
	editableCall := snapshot.At(1).ToolCalls().At(0).Input()
	editableCall.Arguments[0] = '['
	editableMessage := snapshot.At(0).Input()
	editableMessage.Text = "changed"
	if session.History().At(0).Text() != "hello" || session.History().At(1).ToolCalls().At(0).Arguments().String() != "{}" {
		t.Fatal("history snapshot aliases mutable state")
	}
}

func TestBoundedConcurrencyAndStableResults(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	started := make(chan string, 8)
	finished := make(chan string, 8)
	var active, peak atomic.Int32
	var events []tracing.Event // The native recording processor synchronizes concurrent callbacks.
	names := []string{"read", "write", "bash", "custom", "other"}
	releases := make(map[string]chan struct{}, len(names))
	var tools []tool.Tool
	var calls []model.ToolCall
	for i, name := range names {
		releases[name] = make(chan struct{})
		tools = append(tools, tooltest.Fixture{Spec: spec(name), Fn: func(ctx tool.Context, args json.RawMessage) (json.RawMessage, error) {
			n := active.Add(1)
			defer active.Add(-1)
			for p := peak.Load(); n > p; p = peak.Load() {
				if peak.CompareAndSwap(p, n) {
					break
				}
			}
			started <- name
			select {
			case <-releases[name]:
				return tool.Text(name), nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}})
		calls = append(calls, call(fmt.Sprint(i), name))
	}
	step := 0
	m := modelFunc(func(ctx context.Context, req model.Request) (model.Response, error) {
		step++
		if step == 1 {
			return batch(calls...), nil
		}
		if step != 2 || req.Messages().Len() != 3 || req.Messages().At(2).Role() != model.Tool {
			return model.Response{}, fmt.Errorf("unexpected tool follow-up: %+v", req.Messages())
		}
		results := req.Messages().At(2).ToolResults()
		if results.Len() != len(names) {
			return model.Response{}, fmt.Errorf("got %d tool results, want %d", results.Len(), len(names))
		}
		for i, result := range results.All() {
			if result.CallID() != req.Messages().At(1).ToolCalls().At(i).ID() || req.Messages().At(1).ToolCalls().At(i).ProviderID() != fmt.Sprint(i) || result.Name() != names[i] || resultText(result) != names[i] || (result.HasError()) {
				return model.Response{}, fmt.Errorf("result %d lost its call order or content: %+v", i, result)
			}
		}
		return completion("done"), nil
	})
	agent := mustSession(t, sdk.Agent{Tools: tools, Callbacks: sdk.AgentCallbacks{}, Parameters: agentctx.AgentParameters{Model: m, MaxConcurrentTools: 2}}, traceEvents(t, []func(traceObservation){func(ctx traceObservation) {
		events = append(events, ctx.Event)
		if ctx.Event.Kind == "tool_end" {
			finished <- ctx.Event.Attributes["tool"]
		}
	}}))
	run, err := startTask(agent, "go")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(run.Cancel)
	awaitName := func(ch <-chan string, label string) string {
		t.Helper()
		select {
		case name := <-ch:
			return name
		case <-ctx.Done():
			t.Fatalf("timed out waiting for %s", label)
			return ""
		}
	}
	held := awaitName(started, "first concurrent tool")
	next := awaitName(started, "second concurrent tool")
	if held == next || releases[held] == nil || releases[next] == nil {
		t.Fatalf("invalid initial tool admissions: %q, %q", held, next)
	}
	if slices.Index(names, held) > slices.Index(names, next) {
		held, next = next, held
	}
	seen := map[string]bool{held: true, next: true}
	// Hold an earlier call while a later call and the remaining tools finish.
	for i := 1; i < len(names); i++ {
		if i > 1 {
			next = awaitName(started, "next tool")
			if releases[next] == nil || seen[next] {
				t.Fatalf("unknown or repeated tool admission: %q", next)
			}
			seen[next] = true
		}
		close(releases[next])
		if name := awaitName(finished, "tool completion"); name != next {
			t.Fatalf("finished %q, want released tool %q", name, next)
		}
	}
	close(releases[held])
	if _, err := run.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if peak.Load() != 2 {
		t.Fatalf("peak concurrency = %d", peak.Load())
	}
	if len(events) != 23 || events[0].Kind != "task_start" || events[len(events)-1].Kind != "task_end" {
		t.Fatalf("events: %+v", events)
	}
}

func TestTerminalFailures(t *testing.T) {
	providerErr := errors.New("provider down")
	for _, tt := range []struct {
		name     string
		response model.Response
		err      error
		want     error
		limit    int
	}{
		{name: "provider", err: providerErr, want: providerErr},
		{name: "output limit", response: model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{call("1", "side_effect")}}), StopReason: model.OutputLimit}, want: sdk.ErrOutputLimit},
		{name: "refusal", response: model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant}), StopReason: model.Refusal}, want: sdk.ErrRefusal},
		{name: "blocked", response: model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant}), StopReason: model.Blocked}, want: sdk.ErrBlocked},
		{name: "missing calls", response: batch(), want: sdk.ErrInvalidResponse},
		{name: "duplicate IDs", response: batch(call("1", "side_effect"), call("1", "side_effect")), want: sdk.ErrInvalidResponse},
		{name: "missing ID", response: batch(call("", "side_effect")), want: sdk.ErrInvalidResponse},
		{name: "bad role", response: model.Response{Message: model.NewMessage(model.MessageInput{Role: model.User}), StopReason: model.Complete}, want: sdk.ErrInvalidResponse},
		{name: "unknown stop", response: model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant})}, want: sdk.ErrInvalidResponse},
		{name: "calls on complete", response: model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{call("1", "side_effect")}}), StopReason: model.Complete}, want: sdk.ErrInvalidResponse},
		{name: "tool results on complete", response: model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: "1", Name: "side_effect", Data: json.RawMessage("{\"text\":\"invalid\"}")})}}), StopReason: model.Complete}, want: sdk.ErrInvalidResponse},
		{name: "tool results on assistant call", response: model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{call("1", "side_effect")}, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: "1", Name: "side_effect", Data: json.RawMessage("{\"text\":\"invalid\"}")})}}), StopReason: model.ToolCalls}, want: sdk.ErrInvalidResponse},
		{name: "call budget", response: batch(call("1", "side_effect")), want: sdk.ErrModelCallLimit, limit: 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			invoked := false
			a := mustSession(t, sdk.Agent{Tools: []tool.Tool{tooltest.Fixture{Spec: spec("side_effect"), Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) {
				invoked = true
				return nil, nil
			}}}, Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) { return tt.response, tt.err }), MaxModelCalls: tt.limit}})
			s := a
			_, err := runSession(s, context.Background(), "go")
			if !errors.Is(err, tt.want) {
				t.Fatalf("got %v, want %v", err, tt.want)
			}
			if invoked {
				t.Fatal("terminal response executed tools")
			}
			if s.History().Len() == 0 {
				t.Fatal("partial history discarded")
			}
			if _, err := runSession(s, context.Background(), "again"); !errors.Is(err, sdk.ErrAgentFailed) {
				t.Fatalf("failed session resumed: %v", err)
			}
		})
	}
}

func TestTimeoutAndToolPanicRecovery(t *testing.T) {
	step := 0
	m := modelFunc(func(ctx context.Context, r model.Request) (model.Response, error) {
		step++
		if step == 1 {
			return batch(call("slow", "slow"), call("panic", "panic")), nil
		}
		results := r.Messages().At(r.Messages().Len() - 1).ToolResults()
		if (results.At(0).HasError() == false) || !strings.Contains(resultText(results.At(0)), "deadline") || (results.At(1).HasError() == false) || !strings.Contains(resultText(results.At(1)), "panic") {
			t.Errorf("results: %+v", results)
		}
		return completion("recovered"), nil
	})
	a := mustSession(t, sdk.Agent{Tools: []tool.Tool{
		tooltest.Fixture{Spec: spec("slow"), Fn: func(ctx tool.Context, _ json.RawMessage) (json.RawMessage, error) {
			<-ctx.Done()
			return tool.Text("partial output"),
				ctx.Err()
		}},
		tooltest.Fixture{Spec: spec("panic"), Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) {
			panic("test")
		}},
	}, Parameters: agentctx.AgentParameters{Model: m,

		ToolTimeout: 10 * time.Millisecond}})
	result, err := runSession(a, context.Background(), "go")
	if err != nil || result.Text != "recovered" {
		t.Fatalf("%+v, %v", result, err)
	}
	t.Run("model deadline", func(t *testing.T) {
		a := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(ctx context.Context, _ model.Request) (model.Response, error) {
			<-ctx.Done()
			return model.Response{}, ctx.Err()
		}), ModelTimeout: 10 * time.Millisecond}})
		_, err := runSession(a, context.Background(), "go")
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("deadline not preserved: %v", err)
		}
	})
}

func TestBusyAndIndependentSessions(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	setup := sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(ctx context.Context, r model.Request) (model.Response, error) {
		if r.Messages().At(0).Text() == "blocked" {
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
				return model.Response{}, ctx.Err()
			}
		}
		return completion("done"), nil
	})}}
	a := mustSession(t, setup)
	s := a
	done := make(chan error, 1)
	go func() { _, err := runSession(s, context.Background(), "blocked"); done <- err }()
	<-started
	if _, err := runSession(s, context.Background(), "overlap"); !errors.Is(err, sdk.ErrBusy) {
		t.Fatalf("got %v", err)
	}
	if h := s.History(); h.Len() != 1 || h.At(0).Text() != "blocked" {
		t.Fatalf("current working history: %+v", h)
	}
	if _, err := runSession(mustSession(t, setup), context.Background(), "independent"); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestCancellationStopsPendingTools(t *testing.T) {
	started := make(chan struct{})
	var invoked atomic.Int32
	a := mustSession(t, sdk.Agent{

		Tools: []tool.Tool{tooltest.Fixture{Spec: spec("wait"), Fn: func(ctx tool.Context, _ json.RawMessage) (json.RawMessage, error) {
			invoked.Add(1)
			close(started)
			<-ctx.Done()
			return nil, ctx.Err()
		}}}, Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) {
			return batch(call("1", "wait"), call("2", "wait"), call("3", "wait")), nil
		}),
			MaxConcurrentTools: 1}})
	ctx, cancel := context.WithCancel(context.Background())
	s := a
	done := make(chan error, 1)
	go func() { _, err := runSession(s, ctx, "go"); done <- err }()
	<-started
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancellation did not finish")
	}
	if invoked.Load() != 1 {
		t.Fatalf("pending tools executed: %d", invoked.Load())
	}
	if s.History().At(2).ToolResults().Len() != 3 {
		t.Fatal("missing canceled results")
	}
}

func TestTaskEndKeepsSessionBusy(t *testing.T) {
	ending, release := make(chan struct{}), make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	var first atomic.Bool
	a := mustSession(t, sdk.Agent{Callbacks: sdk.AgentCallbacks{}, Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) { return completion("done"), nil })}}, traceEvents(t, []func(traceObservation){func(ctx traceObservation) {
		e := ctx.Event
		if e.Kind == "task_end" && first.CompareAndSwap(false, true) {
			close(ending)
			<-release
		}
	}}))
	s := a
	done := make(chan error, 1)
	go func() { _, err := runSession(s, context.Background(), "first"); done <- err }()
	awaitSignal(t, ending, "task_end callback")
	if _, err := runSession(s, context.Background(), "overlap"); !errors.Is(err, sdk.ErrBusy) {
		t.Errorf("run accepted during task_end: %v", err)
	}
	if s.History().Len() != 2 {
		t.Error("task_end cannot inspect final history")
	}
	close(release)
	if err := awaitError(t, done, "task_end completion"); err != nil {
		t.Fatal(err)
	}
	if _, err := runSession(s, context.Background(), "next"); err != nil {
		t.Fatal(err)
	}
}

func TestInvalidConfiguration(t *testing.T) {
	for _, cfg := range []sdk.Agent{
		{},
		{Parameters: agentctx.AgentParameters{Model: modelFunc(nil), MaxModelCalls: -1}},
		{Parameters: agentctx.AgentParameters{Model: modelFunc(nil), MaxConcurrentTools: -1}},
		{Parameters: agentctx.AgentParameters{Model: modelFunc(nil), ToolTimeout: -time.Second}},
		{Parameters: agentctx.AgentParameters{Model: modelFunc(nil)}, Tools: []tool.Tool{tooltest.Fixture{Spec: spec("same")}, tooltest.Fixture{Spec: spec("same")}}},
	} {
		_, err := sdk.NewSession(context.Background(), &cfg, sdk.SessionConfig{})
		var configErr *sdk.ConfigError
		if !errors.As(err, &configErr) {
			t.Fatalf("expected ConfigError, got %v", err)
		}
	}
}

// runSession joins the asynchronous handle for loop-level assertions.
func runSession(s *sdk.Session, ctx context.Context, message string) (sdk.TaskResult, error) {
	r, err := startTask(s, message)
	if err != nil {
		return sdk.TaskResult{}, err
	}
	result, err := r.Wait(ctx)
	if ctx.Err() != nil {
		r.Cancel()
		return r.Wait(context.Background())
	}
	return result, err
}

func TestModelObserversCannotMutateHistoryOrUsage(t *testing.T) {
	count := int64(7)
	m := modelFunc(func(context.Context, model.Request) (model.Response, error) {
		r := completion("answer")
		input := r.Message.Input()
		input.Reasoning = []string{"summary"}
		r.Message = model.NewMessage(input)
		r.Usage.ReasoningTokens = &count
		r.Metadata.InputTransformations = json.RawMessage(`[]`)
		return r, nil
	})
	session := mustSession(t, sdk.Agent{Callbacks: sdk.AgentCallbacks{AfterModel: []sdk.AfterModelCallback{func(c sdk.ModelResultContext) {
		c.Response.Message = model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "changed"})
		*c.Response.Usage.ReasoningTokens = 99
		c.Response.Metadata.InputTransformations[0] = 'x'
	}}}, Parameters: agentctx.AgentParameters{Model: m}})
	handle, err := startTask(session, "hello")
	if err != nil {
		t.Fatal(err)
	}
	result, err := handle.Wait(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if *result.Usage.ReasoningTokens != 7 || count != 7 || session.History().At(1).Reasoning().At(0) != "summary" {
		t.Fatal("event mutation escaped snapshot")
	}
	*result.Usage.ReasoningTokens = 123
	second, err := handle.Wait(context.Background())
	if err != nil || *second.Usage.ReasoningTokens != 7 {
		t.Fatal("wait result aliases retained run")
	}
}

func TestSchemaValidationRecoversBeforeHandlerExecution(t *testing.T) {
	var handled atomic.Int32
	var validationErrors atomic.Int32
	definition := tool.Definition{Name: "validated", Parameters: map[string]any{
		"type": "object",
		"properties": map[string]any{"value": map[string]any{
			"type": "object", "properties": map[string]any{"amount": map[string]any{"type": "integer"}}, "required": []string{"amount"},
		}},
		"required": []string{"value"},
	}, OutputSchema: tool.TextSchema(),
	}
	makeCall := func(id, name, args string) model.ToolCall {
		return model.NewToolCall(model.ToolCallInput{ID: id, Name: name, Arguments: json.RawMessage(args)})
	}
	initial := []model.ToolCall{
		makeCall("missing-required", "validated", `{}`),
		makeCall("wrong-nested-type", "validated", `{"value":{"amount":"bad"}}`),
		makeCall("valid-sibling", "validated", `{"value":{"amount":3}}`),
		makeCall("unknown-name", "unknown", `{}`),
		makeCall("bad-json", "validated", `[]`),
	}
	step := 0
	m := modelFunc(func(_ context.Context, req model.Request) (model.Response, error) {
		step++
		switch step {
		case 1:
			return batch(initial...), nil
		case 2:
			results := req.Messages().At(req.Messages().Len() - 1).ToolResults()
			if results.Len() != len(initial) {
				t.Errorf("batch result count: %d", results.Len())
				return model.Response{}, errors.New("missing results")
			}
			for i, result := range results.All() {
				if result.CallID() != req.Messages().At(req.Messages().Len()-2).ToolCalls().At(i).ID() || req.Messages().At(req.Messages().Len()-2).ToolCalls().At(i).ProviderID() != initial[i].ID() || result.Name() != initial[i].Name() {
					t.Errorf("result identity/order: %+v", results)
				}
				if i == 2 {
					if (result.HasError()) || resultText(result) != "accepted" {
						t.Errorf("valid sibling did not execute: %+v", result)
					}
				} else if (result.HasError() == false) || resultText(result) == "" {
					t.Errorf("invalid call did not produce useful error: %+v", result)
				}
			}
			if !strings.Contains(resultText(results.At(1)), "amount") {
				t.Errorf("nested validation lacks useful path: %s", resultText(results.At(1)))
			}
			if handled.Load() != 1 {
				t.Errorf("invalid calls reached handler: %d executions", handled.Load())
			}
			return batch(makeCall("corrected", "validated", `{"value":{"amount":7}}`)), nil
		case 3:
			results := req.Messages().At(req.Messages().Len() - 1).ToolResults()
			if results.Len() != 1 || results.At(0).CallID() != req.Messages().At(req.Messages().Len()-2).ToolCalls().At(0).ID() || req.Messages().At(req.Messages().Len()-2).ToolCalls().At(0).ProviderID() != "corrected" || (results.At(0).HasError()) || resultText(results.At(0)) != "accepted" {
				t.Errorf("corrected result: %+v", results)
			}
			if handled.Load() != 2 {
				t.Errorf("corrected handler execution count: %d", handled.Load())
			}
			return completion("recovered"), nil
		case 4:
			return completion("follow-up"), nil
		default:
			return model.Response{}, errors.New("unexpected model call")
		}
	})
	session := mustSession(t, sdk.Agent{Tools: []tool.Tool{tooltest.Fixture{Spec: definition, Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) {
		handled.Add(1)
		return tool.Text("accepted"), nil
	}}}, Callbacks: sdk.AgentCallbacks{}, Parameters: agentctx.AgentParameters{Model: m},
	}, traceEvents(t, []func(traceObservation){func(ctx traceObservation) {
		event := ctx.Event
		if event.Kind == "tool_end" && event.Attributes["outcome"] == "error" {
			validationErrors.Add(1)
		}
	}}))
	result, err := runSession(session, context.Background(), "validate and recover")
	if err != nil || result.Text != "recovered" {
		t.Fatalf("run failed instead of recovering: %+v %v", result, err)
	}
	if validationErrors.Load() < 2 {
		t.Fatalf("schema errors not surfaced as failed tool events: %d", validationErrors.Load())
	}
	followup, err := runSession(session, context.Background(), "next")
	if err != nil || followup.Text != "follow-up" {
		t.Fatalf("agent could not continue: %+v %v", followup, err)
	}
}
