package sdk_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/capability"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"

	"github.com/tfukaza/zenloop/sdk/internal/integration/testkit"
)

func TestUpdatePreservesInFlightTask(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	oldToolRan := false
	endCalls := 0
	oldModel := testkit.ModelFunc(func(c context.Context, r model.Request) (model.Response, error) {
		if oldToolRan {
			return testkit.Completion("original task"), nil
		}
		close(entered)
		select {
		case <-release:
		case <-c.Done():
			return model.Response{}, c.Err()
		}
		return testkit.Batch(testkit.Call("old-call", "old_tool")), nil
	})
	var nextModel model.Model = testkit.ModelFunc(func(c context.Context, r model.Request) (model.Response, error) {
		if !oldToolRan || !strings.Contains(r.SystemPrompt(), "new prompt") || r.Tools().Len() != 1 || r.Tools().At(0).Name() != "new_tool" || testkit.ResultText(r.Messages().At(2).ToolResults().At(0)) != "old result" {
			t.Errorf("inconsistent next turn: %+v", r)
		}
		return testkit.Completion("updated"), nil
	})
	session := testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: oldModel, SystemPrompt: "old prompt"}, Tools: []tool.Tool{tooltest.Fixture{Spec: testkit.Spec("old_tool"), Fn: func(c tool.Context, _ json.RawMessage) (json.RawMessage, error) {
		if c.Agent.Parameters.SystemPrompt != "old prompt" {
			t.Error("tool snapshot changed")
		}
		oldToolRan = true
		return tool.Text("old result"), nil
	}}}, Callbacks: sdk.AgentCallbacks{ReviewTaskResult: func(c sdk.TaskReviewContext) (sdk.TaskReviewDecision, error) {
		endCalls++
		if c.Agent.Parameters.SystemPrompt != "new prompt" {
			t.Error("hook ran before queued config application")
		}
		return sdk.TaskReviewDecision{}, nil
	}}})
	run, err := startTask(session, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer run.Cancel()
	testkit.AwaitSignal(t, entered, "model entry")
	prompt := "new prompt"
	tools := []tool.Tool{tooltest.Fixture{Spec: testkit.Spec("new_tool")}}
	op, err := session.Update(ctx, sdk.AgentUpdate{Parameters: sdk.AgentParametersUpdate{Model: &nextModel, SystemPrompt: &prompt}, Tools: &tools})
	if err != nil {
		t.Fatal(err)
	}
	prompt = "caller mutation"
	tools[0] = nil
	close(release)
	_, err = run.Wait(ctx)
	if err != nil {
		t.Fatal(err)
	}
	nextTaskErr := op.Wait(ctx)
	nextTask := session.CurrentRunForTest()
	err = nextTaskErr
	if err != nil {
		t.Fatal(err)
	}
	if nextTask != run {
		t.Fatal("queued update did not continue the original task")
	}
	result, err := nextTask.Wait(ctx)
	if err != nil || result.Text != "updated" || endCalls != 1 {
		t.Fatalf("result=%+v err=%v", result, err)
	}
}

func TestPartialUpdatesAndOwnership(t *testing.T) {
	beforeCalls := 0
	session := testkit.MustSession(t, sdk.Agent{
		Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
			if r.Messages().At(r.Messages().Len()-1).Text() == "verify clear" && (r.Tools().Len() != 0 || !strings.Contains(r.SystemPrompt(), "<system-prompt>\n\n</system-prompt>")) {
				t.Errorf("cleared selections or callback still active: %+v", r)
			}
			return testkit.Completion("ok"), nil
		}), SystemPrompt: "keep"},
		Tools:  []tool.Tool{tooltest.Fixture{Spec: testkit.Spec("ordinary")}},
		Skills: []skill.Definition{{Name: "example", Description: "example", Instructions: "Read the instructions."}},
		Callbacks: sdk.AgentCallbacks{
			SystemPrompt: sdk.StaticSystemPrompt("callback"),
			BeforeModel:  []sdk.BeforeModelCallback{func(sdk.ModelRequestContext) error { beforeCalls++; return nil }},
		},
	})
	root := session
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Go(func() {
			name := "name"
			limit := 8
			if i%2 == 0 {
				if err := waitUpdate(root, t.Context(), sdk.AgentUpdate{Name: &name}); err != nil {
					t.Error(err)
				}
			} else {
				if err := waitUpdate(root, t.Context(), sdk.AgentUpdate{Parameters: sdk.AgentParametersUpdate{MaxConcurrentTools: &limit}}); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	if root.Name() != "name" || root.Parameters().MaxConcurrentTools != 8 || root.Parameters().SystemPrompt != "keep" {
		t.Fatal("disjoint updates lost")
	}
	invalid := -1
	invalidName := "must not publish"
	if err := waitUpdate(root, t.Context(), sdk.AgentUpdate{Name: &invalidName, Parameters: sdk.AgentParametersUpdate{MaxConcurrentTools: &invalid}}); err == nil {
		t.Fatal("accepted invalid patch")
	}
	if root.Name() != "name" || root.Parameters().MaxConcurrentTools != 8 {
		t.Fatal("invalid patch published")
	}
	var nilModel model.Model
	if err := waitUpdate(root, t.Context(), sdk.AgentUpdate{Name: &invalidName, Parameters: sdk.AgentParametersUpdate{Model: &nilModel}}); err == nil || root.Name() != "name" || root.Parameters().Model == nil {
		t.Fatal("nil model update was accepted or partially published")
	}
	empty := ""
	noSkills := []skill.Definition{}
	noTools := []tool.Tool{}
	var noCallback sdk.SystemPromptCallback
	zero := 0
	if err := waitUpdate(root, t.Context(), sdk.AgentUpdate{Parameters: sdk.AgentParametersUpdate{SystemPrompt: &empty, MaxConcurrentTools: &zero}, Tools: &noTools, Skills: &noSkills, Callbacks: sdk.AgentCallbacksUpdate{SystemPrompt: &noCallback}}); err != nil {
		t.Fatal(err)
	}
	d := root.Definition()
	if len(d.Tools) != 0 || d.Parameters.SystemPrompt != "" || d.Parameters.MaxConcurrentTools != 4 || len(d.Skills) != 0 || d.Callbacks.SystemPrompt != nil {
		t.Fatal("explicit clear/default failed")
	}
	d.Parameters.SystemPrompt = "mutated"
	if root.Parameters().SystemPrompt != "" {
		t.Fatal("definition aliases baseline")
	}
	run, err := startTask(session, "verify clear")
	if err != nil {
		t.Fatal(err)
	}
	wait, cancelWait := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancelWait()
	if _, err := run.Wait(wait); err != nil {
		t.Fatal(err)
	}
	if beforeCalls < 1 {
		t.Fatal("updating one callback removed an omitted sibling")
	}
	if err := waitUpdate(root, nil, sdk.AgentUpdate{}); err == nil {
		t.Fatal("nil context accepted")
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := waitUpdate(root, canceled, sdk.AgentUpdate{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation: %v", err)
	}
	session.Cancel()
	if err := waitUpdate(root, t.Context(), sdk.AgentUpdate{}); !errors.Is(err, sdk.ErrSessionClosed) {
		t.Fatalf("closed session update: %v", err)
	}
}

func TestConfigureOverridesAreEphemeralAndReentrant(t *testing.T) {
	var session *sdk.Session
	calls := 0
	m := testkit.ModelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		calls++
		expected := "temporary"
		if calls >= 2 {
			expected = "persistent"
		}
		if !strings.Contains(r.SystemPrompt(), expected) {
			t.Errorf("prompt=%s want %s", r.SystemPrompt(), expected)
		}
		if calls == 1 {
			return testkit.Batch(testkit.Call("continue", "noop")), nil
		}
		return testkit.Completion("ok"), nil
	})
	configureCalls := 0
	var queued *sdk.OperationHandle
	session = testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: m, SystemPrompt: "initial"}, Tools: []tool.Tool{tooltest.Fixture{Spec: testkit.Spec("noop"), Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) {
		return tool.Text("continue"), nil
	}}}, Callbacks: sdk.AgentCallbacks{Configure: func(c sdk.ConfigurationContext) (sdk.AgentUpdate, error) {
		configureCalls++
		if configureCalls > 1 {
			return sdk.AgentUpdate{}, nil
		}
		persistent := "persistent"
		var err error
		queued, err = session.Update(c, sdk.AgentUpdate{Parameters: sdk.AgentParametersUpdate{SystemPrompt: &persistent}})
		if err != nil {
			return sdk.AgentUpdate{}, err
		}
		c.Definition.Parameters.SystemPrompt = "snapshot mutation"
		temporary := "temporary"
		return sdk.AgentUpdate{Parameters: sdk.AgentParametersUpdate{SystemPrompt: &temporary}}, nil
	}}})
	r, err := startTask(session, "go")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, err := r.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	nextTaskErr := queued.Wait(ctx)
	nextTask := session.CurrentRunForTest()
	err = nextTaskErr
	if err != nil {
		t.Fatal(err)
	}
	if _, err = nextTask.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if configureCalls != 2 || session.Parameters().SystemPrompt != "persistent" {
		t.Fatal("override escaped turn")
	}
}

func TestConfigureFailureStopsGeneration(t *testing.T) {
	sentinel := errors.New("configuration failed")
	for _, cancelMode := range []bool{false, true} {
		t.Run(map[bool]string{false: "error", true: "cancellation"}[cancelMode], func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			s, err := sdk.NewSession(ctx, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) {
				t.Error("unexpected inference")
				return testkit.Completion("bad"), nil
			})}, Callbacks: sdk.AgentCallbacks{Configure: func(sdk.ConfigurationContext) (sdk.AgentUpdate, error) {
				if cancelMode {
					cancel()
					return sdk.AgentUpdate{}, nil
				}
				return sdk.AgentUpdate{}, sentinel
			}}}, sdk.SessionConfig{WorkingDir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close(context.Background())
			r, err := startTask(s, "go")
			if err != nil {
				t.Fatal(err)
			}
			wait, cancelWait := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancelWait()
			_, err = r.Wait(wait)
			want := sentinel
			if cancelMode {
				want = context.Canceled
			}
			if !errors.Is(err, want) {
				t.Fatalf("got %v want %v", err, want)
			}
		})
	}
}

func TestUpdateRetainsRecursiveGraphAndRejectsInvalidEdges(t *testing.T) {
	modelImpl := testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) {
		return testkit.Completion("ok"), nil
	})
	root := &sdk.Agent{Name: "root", Description: "root description", Parameters: agentctx.AgentParameters{Model: modelImpl}}
	helper := &sdk.Agent{Name: "helper", Description: "helper description", Parameters: agentctx.AgentParameters{Model: modelImpl}}
	root.Subagents = []*sdk.Agent{root, helper}
	helper.Subagents = []*sdk.Agent{root}
	session, err := sdk.NewSession(t.Context(), root, sdk.SessionConfig{WorkingDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close(context.Background()) })
	renamed := "renamed"
	if err = waitUpdate(session, t.Context(), sdk.AgentUpdate{Name: &renamed}); err != nil {
		t.Fatal(err)
	}
	definition := session.Definition()
	if definition.Subagents[0] != definition || definition.Subagents[1].Subagents[0] != definition {
		t.Fatal("runtime update broke shared recursive graph")
	}
	definition.Subagents[1].Name = "snapshot mutation"
	if got := session.Subagents()[1].Name; got != "helper" {
		t.Fatalf("snapshot changed retained graph: %s", got)
	}
	for _, bad := range []string{"helper", "   "} {
		if err = waitUpdate(session, t.Context(), sdk.AgentUpdate{Name: &bad}); err == nil {
			t.Fatalf("accepted invalid recursive root name %q", bad)
		}
		if got := session.Name(); got != "renamed" {
			t.Fatalf("invalid update published: %s", got)
		}
	}
	whitespace := "\t "
	if err = waitUpdate(session, t.Context(), sdk.AgentUpdate{Description: &whitespace}); err == nil {
		t.Fatal("accepted blank recursive description")
	}
}

func TestTurnConfigurationPinsCallbacksAndCounting(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	entered, release := make(chan struct{}), make(chan struct{})
	var order []string
	old, next := &testkit.CountingModel{}, &testkit.CountingModel{}
	clients := map[string]*testkit.CountingModel{"old": old, "next": next}
	callbacks := func(name string) sdk.AgentCallbacks {
		check := func(agent *agentctx.Agent) {
			if agent.Name != name || agent.Parameters.Model != clients[name] || agent.Parameters.SystemPrompt != name {
				t.Errorf("inconsistent %s callback snapshot: %+v", name, agent)
			}
		}
		return sdk.AgentCallbacks{
			Configure: func(c sdk.ConfigurationContext) (sdk.AgentUpdate, error) {
				check(c.Agent)
				order = append(order, "configure-"+name)
				return sdk.AgentUpdate{}, nil
			},
			PrepareContext: func(c sdk.ModelCallContext) (sdk.ContextPreparation, error) {
				check(c.Agent)
				order = append(order, "prepare-"+name)
				return sdk.ContextPreparation{}, nil
			},
			SystemPrompt: func(c sdk.PromptContext) (string, error) {
				check(c.Agent)
				order = append(order, "prompt-"+name)
				return name, nil
			},

			BeforeModel: []sdk.BeforeModelCallback{func(c sdk.ModelRequestContext) error {
				check(c.Agent)
				order = append(order, "before-"+name)
				count, err := c.Request.TokenCount(c)
				if err == nil && (!count.Known || count.Model != name) {
					t.Errorf("wrong counter for %s: %+v", name, count)
				}
				return err
			}},
		}
	}
	for name, client := range clients {
		client.Count = func(_ context.Context, request model.Request) (model.TokenCount, error) {
			order = append(order, "count-"+name)
			if !strings.Contains(request.SystemPrompt(), "<system-prompt>\n"+name+"\n") || request.Tools().Len() != 1 || request.Tools().At(0).Name() != name {
				t.Errorf("inconsistent %s counting request: %+v", name, request)
			}
			return model.TokenCount{Known: true, Tokens: 10, Model: name}, nil
		}
	}
	old.ModelFunc = func(c context.Context, _ model.Request) (model.Response, error) {
		order = append(order, "generate-old")
		if len(order) > 10 {
			return testkit.Completion("old done"), nil
		}
		close(entered)
		select {
		case <-release:
			return testkit.Batch(testkit.Call("old-call", "old")), nil
		case <-c.Done():
			return model.Response{}, c.Err()
		}
	}
	next.ModelFunc = func(context.Context, model.Request) (model.Response, error) {
		order = append(order, "generate-next")
		return testkit.Completion("done"), nil
	}
	session := testkit.MustSession(t, sdk.Agent{Name: "old", Parameters: agentctx.AgentParameters{Model: old, SystemPrompt: "old"}, Callbacks: callbacks("old"), Tools: []tool.Tool{tooltest.Fixture{Spec: testkit.Spec("old"), Fn: func(c tool.Context, _ json.RawMessage) (json.RawMessage, error) {
		if c.Agent.Name != "old" || c.Agent.Parameters.Model != old {
			t.Errorf("tool observed replacement configuration: %+v", c.Agent)
		}
		order = append(order, "tool-old")
		return tool.Text("old result"), nil
	}}}})
	run, err := startTask(session, "go")
	if err != nil {
		t.Fatal(err)
	}
	defer run.Cancel()
	testkit.AwaitSignal(t, entered, "original model request")
	name := "next"
	var selected model.Model = next
	nextCallbacks := callbacks("next")
	nextTools := []tool.Tool{tooltest.Fixture{Spec: testkit.Spec("next")}}
	queued, err := session.Update(ctx, sdk.AgentUpdate{Name: &name, Parameters: sdk.AgentParametersUpdate{Model: &selected, SystemPrompt: &name}, Tools: &nextTools, Callbacks: sdk.AgentCallbacksUpdate{Configure: &nextCallbacks.Configure, PrepareContext: &nextCallbacks.PrepareContext, SystemPrompt: &nextCallbacks.SystemPrompt, BeforeModel: &nextCallbacks.BeforeModel}})
	if err != nil {
		t.Fatal(err)
	}
	close(release)
	if _, err := run.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	nextTaskErr := queued.Wait(ctx)
	nextTask := session.CurrentRunForTest()
	err = nextTaskErr
	if err != nil {
		t.Fatal(err)
	}
	if _, err = nextTask.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	want := []string{"configure-old", "prepare-old", "prompt-old", "before-old", "count-old", "generate-old", "tool-old", "configure-next", "prepare-next", "prompt-next", "before-next", "count-next", "generate-next"}
	if !reflect.DeepEqual(order, want) {
		t.Fatalf("turn resolution/counting order: %v", order)
	}
}

func TestUpdateLoweredBudgetAppliesAtNextTurn(t *testing.T) {
	var session *sdk.Session
	modelCalls, toolCalls := 0, 0
	var queued *sdk.OperationHandle
	session = testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{MaxModelCalls: 3, Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) {
		modelCalls++
		if modelCalls == 2 {
			return testkit.Completion("old task done"), nil
		}
		if modelCalls == 3 {
			return testkit.Batch(testkit.Call("blocked", "lower_budget")), nil
		}
		return testkit.Batch(testkit.Call("change-budget", "lower_budget")), nil
	})}, Tools: []tool.Tool{tooltest.Fixture{Spec: testkit.Spec("lower_budget"), Fn: func(c tool.Context, _ json.RawMessage) (json.RawMessage, error) {
		toolCalls++
		limit := 1
		var err error
		queued, err = session.Update(c, sdk.AgentUpdate{Parameters: sdk.AgentParametersUpdate{MaxModelCalls: &limit}})
		return tool.Text("lowered"),
			err
	}}}})
	run, err := startTask(session, "go")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	result, err := run.Wait(ctx)
	if !errors.Is(err, sdk.ErrModelCallLimit) {
		t.Fatal(err)
	}
	nextTaskErr := queued.Wait(ctx)
	nextTask := session.CurrentRunForTest()
	err = nextTaskErr
	if err != nil {
		t.Fatal(err)
	}
	if nextTask != run {
		t.Fatal("lowered budget escaped original task")
	}
	if _, err = nextTask.Wait(ctx); !errors.Is(err, sdk.ErrModelCallLimit) {
		t.Fatal(err)
	}
	if modelCalls != 1 || toolCalls != 1 || result.ModelCalls != 1 || result.ToolCalls != 1 {
		t.Fatalf("lowered budget: result=%+v model=%d tool=%d err=%v", result, modelCalls, toolCalls, err)
	}
}

func waitUpdate(a *sdk.Session, ctx context.Context, u sdk.AgentUpdate) error {
	h, err := a.Update(ctx, u)
	if err != nil {
		return err
	}
	taskErr := h.Wait(ctx)
	task := a.CurrentRunForTest()
	err = taskErr
	if err != nil || task == nil {
		return err
	}
	_, err = task.Wait(ctx)
	return err
}

func TestIdleConfigurationDoesNotRunModel(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	var calls atomic.Int32
	s := testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		calls.Add(1)
		if !strings.Contains(r.SystemPrompt(), "updated guidance") {
			t.Error("new prompt missing")
		}
		return testkit.Completion("done"), nil
	})}})
	prompt := "updated guidance"
	h, err := s.Update(ctx, sdk.AgentUpdate{Parameters: sdk.AgentParametersUpdate{SystemPrompt: &prompt}})
	if err != nil {
		t.Fatal(err)
	}
	err = h.Wait(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 0 || len(sdk.RunSlotForTest(s)) != 0 || s.Parameters().SystemPrompt != prompt {
		t.Fatal("idle update invoked inference or did not apply")
	}
	next, err := startTask(s, "start")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = next.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatalf("calls=%d", calls.Load())
	}
}

func TestIdleConfigurationBatchesAndMixedMessages(t *testing.T) {
	for _, mixed := range []bool{false, true} {
		t.Run(map[bool]string{false: "configuration_only", true: "with_message"}[mixed], func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			var calls atomic.Int32
			s, err := sdk.NewSession(ctx, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
				calls.Add(1)
				if !strings.Contains(r.SystemPrompt(), "last prompt") {
					t.Error("queued configuration missing from request")
				}
				found := false
				for _, msg := range r.Messages().All() {
					found = found || msg.Text() == "work"
				}
				if !found {
					t.Error("queued message missing")
				}
				return testkit.Completion("done"), nil
			})}}, sdk.SessionConfig{WorkingDir: t.TempDir(), QueueLimits: sdk.QueueLimits{BatchSize: 1}})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Close(context.Background()) })
			var handles []*sdk.OperationHandle
			err = s.EditContext(ctx, func(sdk.ContextEditContext) error {
				for _, prompt := range []string{"first prompt", "last prompt"} {
					h, e := s.Update(ctx, sdk.AgentUpdate{Parameters: sdk.AgentParametersUpdate{SystemPrompt: &prompt}})
					if e != nil {
						return e
					}
					handles = append(handles, h)
				}
				if mixed {
					text := "work"
					h, e := s.Submit(ctx, sdk.Operation{Input: &sdk.UserMessage{Text: text}, Urgency: messaging.Normal})
					if e != nil {
						return e
					}
					handles = append(handles, h)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			for i, h := range handles {
				e := h.Wait(ctx)
				task := s.CurrentRunForTest()
				if e != nil {
					t.Fatal(e)
				}
				if !mixed && task != nil {
					t.Fatalf("configuration %d created task", i)
				}
				if mixed && i == len(handles)-1 {
					if task == nil {
						t.Fatal("message created no task")
					}
					if _, e = task.Wait(ctx); e != nil {
						t.Fatal(e)
					}
				}
			}
			if err = s.WaitIdle(ctx); err != nil {
				t.Fatal(err)
			}
			want := int32(0)
			if mixed {
				want = 1
			}
			if calls.Load() != want || len(sdk.RunSlotForTest(s)) != int(want) {
				t.Fatalf("calls=%d tasks=%d want=%d", calls.Load(), len(sdk.RunSlotForTest(s)), want)
			}
			if s.Parameters().SystemPrompt != "last prompt" {
				t.Fatal("configuration batches did not drain")
			}
		})
	}
}

func TestExecutionUpdatesComposeWithoutEnablingTools(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	selected, _ := tool.WithExecution(tooltest.Fixture{Spec: testkit.Spec("example")}, tool.ExecutionOptions{Mode: tool.ModelChoice, Timeout: time.Second})
	s := testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(nil)}, Tools: []tool.Tool{selected}, Capabilities: capability.Update{Tools: map[string]bool{"example": false}}})
	var handles []*sdk.OperationHandle
	timeout := 5 * time.Second
	mode := tool.BackgroundOnly
	err := s.EditContext(ctx, func(sdk.ContextEditContext) error {
		for _, patch := range []sdk.AgentUpdate{
			{Execution: map[string]sdk.ToolExecutionUpdate{"example": {Timeout: &timeout}}},
			{Execution: map[string]sdk.ToolExecutionUpdate{"example": {Mode: &mode}}},
		} {
			h, err := s.Update(ctx, patch)
			if err != nil {
				return err
			}
			handles = append(handles, h)
		}
		timeout = time.Hour
		mode = tool.ForegroundOnly
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range handles {
		if err := h.Wait(ctx); err != nil {
			t.Fatalf("err=%v", err)
		}
	}
	definition := s.Definition()
	policy := tool.Execution(definition.Tools[0])
	if policy.Timeout != 5*time.Second || policy.Mode != tool.BackgroundOnly || s.Capabilities().Tools["example"] {
		t.Fatalf("policy=%+v capabilities=%+v", policy, s.Capabilities())
	}
	if len(sdk.RunSlotForTest(s)) != 0 {
		t.Fatal("execution update ran a task")
	}
	unknown := sdk.AgentUpdate{Execution: map[string]sdk.ToolExecutionUpdate{"missing": {Timeout: new(time.Second)}}}
	h, err := s.Update(ctx, unknown)
	if err != nil {
		t.Fatal(err)
	}
	if err = h.Wait(ctx); err == nil {
		t.Fatal("unknown execution name accepted")
	}
}

func TestUpdateUrgencyPreservesTheCompleteToolBatch(t *testing.T) {
	for _, urgency := range []messaging.Urgency{messaging.Urgent, messaging.Normal, messaging.Unspecified} {
		t.Run(fmt.Sprint(urgency), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			entered, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			defer once.Do(func() { close(release) })
			calls, tools := 0, 0
			m := testkit.ModelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
				calls++
				if calls == 1 {
					return testkit.Batch(testkit.Call("first", "old"), testkit.Call("second", "old")), nil
				}
				if tools != 2 || r.Messages().At(2).ToolResults().Len() != 2 {
					return model.Response{}, errors.New("update interrupted a tool batch")
				}
				changed := urgency != messaging.Normal || calls >= 3
				if strings.Contains(r.SystemPrompt(), "new guidance") != changed || (r.Tools().Len() == 0) != changed {
					return model.Response{}, errors.New("configuration applied at the wrong boundary")
				}
				return testkit.Completion("done"), nil
			})
			s := testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: m, SystemPrompt: "old guidance", MaxConcurrentTools: 1}, Tools: []tool.Tool{
				tooltest.Fixture{Spec: testkit.Spec("old"), Fn: func(c tool.Context, _ json.RawMessage) (json.RawMessage, error) {
					if tools == 0 {
						close(entered)
						select {
						case <-release:
						case <-c.Done():
							return nil, c.Err()
						}
					}
					if c.Agent.Parameters.SystemPrompt != "old guidance" {
						return nil, errors.New("in-flight tool configuration changed")
					}
					tools++
					return tool.Text("old result"), nil
				}},
			}})
			task, err := startTask(s, "start")
			if err != nil {
				t.Fatal(err)
			}
			testkit.AwaitSignal(t, entered, "tool batch")
			prompt := "new guidance"
			empty := []tool.Tool{}
			patch := sdk.AgentUpdate{Parameters: sdk.AgentParametersUpdate{SystemPrompt: &prompt}, Tools: &empty}
			op, err := s.Submit(ctx, sdk.Operation{Update: &patch, Urgency: urgency})
			if err != nil {
				t.Fatal(err)
			}
			select {
			case <-op.Done():
				t.Fatal("update applied before the tool batch finished")
			default:
			}
			once.Do(func() { close(release) })
			if _, err := task.Wait(ctx); err != nil {
				t.Fatal(err)
			}
			if err := op.Wait(ctx); err != nil {
				t.Fatal(err)
			}
			want := 3
			if urgency != messaging.Normal {
				want = 2
			}
			if calls != want {
				t.Fatalf("model calls = %d, want %d", calls, want)
			}
		})
	}
}

func TestCatalogUpdatesRemainInRetainedHistory(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	calls := 0
	m := testkit.ModelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		calls++
		var notices string
		for _, message := range r.Messages().All() {
			if message.Role() == model.Developer {
				notices += message.Text()
			}
		}
		for _, want := range []string{`key="skills/new"`, `key="skills/old"`, `state="removed"`, `agents/definition/unsafe&lt;&amp;&gt;`} {
			if !strings.Contains(notices, want) {
				return model.Response{}, fmt.Errorf("missing retained update %q: %s", want, notices)
			}
		}
		if r.RequestOnlyMessages().Len() != 0 || strings.Contains(r.SystemPrompt(), "skills://") {
			return model.Response{}, errors.New("catalog update entered notice or system prompt")
		}
		return testkit.Completion("done"), nil
	})
	s := testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}, Skills: []skill.Definition{{Name: "old", Description: "Old", Instructions: "Read the instructions."}}})
	var handles []*sdk.OperationHandle
	err := s.EditContext(ctx, func(sdk.ContextEditContext) error {
		for _, description := range []string{"Intermediate", "Final <description>"} {
			selected := []skill.Definition{{Name: "new", Description: description, Instructions: "Read the instructions."}}
			children := []*sdk.Agent{{Name: "unsafe<&>", Description: "escaped", Parameters: agentctx.AgentParameters{Model: m}}}
			h, err := s.Submit(ctx, sdk.Operation{Update: &sdk.AgentUpdate{Skills: &selected, Subagents: &children}, Urgency: messaging.Urgent})
			if err != nil {
				return err
			}
			handles = append(handles, h)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range handles {
		if err := h.Wait(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	task, err := startTask(s, "follow up")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := task.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := runSession(s, ctx, "second follow up"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(s.History().At(0).Text(), "[Runtime context]") || calls != 2 {
		t.Fatalf("catalog updates were not retained across requests: %d", calls)
	}
}

func TestUpdatePriorityIsFIFOWithinEachLane(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var prompts []string
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	defer once.Do(func() { close(release) })
	started := false
	m := testkit.ModelFunc(func(c context.Context, r model.Request) (model.Response, error) {
		if !started {
			started = true
			close(entered)
			select {
			case <-release:
			case <-c.Done():
				return model.Response{}, c.Err()
			}
			return testkit.Batch(testkit.Call("initial", "noop")), nil
		}
		for _, prompt := range []string{"urgent-one", "urgent-two", "normal-one", "normal-two"} {
			if strings.Contains(r.SystemPrompt(), "<system-prompt>\n"+prompt+"\n") {
				prompts = append(prompts, prompt)
			}
		}
		if len(prompts) == 1 {
			return testkit.Batch(testkit.Call("work", "noop")), nil
		}
		return testkit.Completion("done"), nil
	})
	s, err := sdk.NewSession(ctx, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}, Tools: []tool.Tool{tooltest.Fixture{Spec: testkit.Spec("noop"), Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) { return tool.Text("ok"), nil }}}}, sdk.SessionConfig{QueueLimits: sdk.QueueLimits{BatchSize: 1}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	task, err := startTask(s, "hold while updates queue")
	if err != nil {
		t.Fatal(err)
	}
	testkit.AwaitSignal(t, entered, "first model request")
	var handles []*sdk.OperationHandle
	err = func() error {
		for _, queued := range []struct {
			prompt  string
			urgency messaging.Urgency
		}{{"normal-one", messaging.Normal}, {"urgent-one", messaging.Urgent}, {"normal-two", messaging.Normal}, {"urgent-two", messaging.Urgent}} {
			patch := sdk.AgentUpdate{Parameters: sdk.AgentParametersUpdate{SystemPrompt: &queued.prompt}}
			h, err := s.Submit(ctx, sdk.Operation{Update: &patch, Urgency: queued.urgency})
			if err != nil {
				return err
			}
			handles = append(handles, h)
		}
		return nil
	}()
	if err != nil {
		t.Fatal(err)
	}
	once.Do(func() { close(release) })
	if _, err := task.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	for _, h := range handles {
		if err := h.Wait(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if strings.Join(prompts, ",") != "urgent-one,urgent-two,normal-one,normal-two" {
		t.Fatalf("application order=%v", prompts)
	}
}
