package sdk_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/internal/tooltest"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/tool"
)

func TestUpdatePreservesInFlightTask(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	oldToolRan := false
	endCalls := 0
	oldModel := modelFunc(func(c context.Context, r model.Request) (model.Response, error) {
		if oldToolRan {
			return completion("original task"), nil
		}
		close(entered)
		select {
		case <-release:
		case <-c.Done():
			return model.Response{}, c.Err()
		}
		return batch(call("old-call", "old_tool")), nil
	})
	var nextModel model.Model = modelFunc(func(c context.Context, r model.Request) (model.Response, error) {
		if !oldToolRan || !strings.Contains(r.SystemPrompt(), "new prompt") || r.Tools().Len() != 1 || r.Tools().At(0).Name() != "new_tool" || resultText(r.Messages().At(2).ToolResults().At(0)) != "old result" {
			t.Errorf("inconsistent next turn: %+v", r)
		}
		return completion("updated"), nil
	})
	session := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: oldModel, SystemPrompt: "old prompt"}, Tools: []tool.Tool{tooltest.Fixture{Spec: spec("old_tool"), Fn: func(c tool.Context, _ json.RawMessage) (json.RawMessage, error) {
		if c.Agent.Parameters.SystemPrompt != "old prompt" {
			t.Error("tool snapshot changed")
		}
		oldToolRan = true
		return tool.Text("old result"), nil
	}}}, Callbacks: sdk.AgentCallbacks{ReviewTaskResult: func(c sdk.TaskEndContext) (sdk.TaskEndDecision, error) {
		endCalls++
		if c.Agent.Parameters.SystemPrompt != "new prompt" {
			t.Error("hook ran before queued config application")
		}
		return sdk.TaskEndDecision{}, nil
	}}})
	run, err := sdk.StartTaskForTest(session, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer run.Cancel()
	awaitSignal(t, entered, "model entry")
	prompt := "new prompt"
	tools := []tool.Tool{tooltest.Fixture{Spec: spec("new_tool")}}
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
	nextTask, err := op.Wait(ctx)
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
	session := mustSession(t, sdk.Agent{
		Parameters: agentctx.AgentParameters{Model: modelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
			if r.Messages().At(r.Messages().Len()-1).Text() == "verify clear" && (r.Tools().Len() != 0 || !strings.Contains(r.SystemPrompt(), "<system-prompt>\n\n</system-prompt>")) {
				t.Errorf("cleared selections or callback still active: %+v", r)
			}
			return completion("ok"), nil
		}), SystemPrompt: "keep"},
		Tools:  []tool.Tool{tooltest.Fixture{Spec: spec("ordinary")}},
		Skills: []skill.Definition{{Name: "example", Description: "example", Path: "example/SKILL.md"}},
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
	run, err := sdk.StartTaskForTest(session, "verify clear")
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
	m := modelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		calls++
		expected := "temporary"
		if calls >= 2 {
			expected = "persistent"
		}
		if !strings.Contains(r.SystemPrompt(), expected) {
			t.Errorf("prompt=%s want %s", r.SystemPrompt(), expected)
		}
		if calls == 1 {
			return batch(call("continue", "noop")), nil
		}
		return completion("ok"), nil
	})
	configureCalls := 0
	var queued *sdk.OperationHandle
	session = mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: m, SystemPrompt: "initial"}, Tools: []tool.Tool{tooltest.Fixture{Spec: spec("noop"), Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) {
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
	r, err := sdk.StartTaskForTest(session, "go")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, err := r.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	nextTask, err := queued.Wait(ctx)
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
			s, err := sdk.NewSession(ctx, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) {
				t.Error("unexpected inference")
				return completion("bad"), nil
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
			r, err := sdk.StartTaskForTest(s, "go")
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
	modelImpl := modelFunc(func(context.Context, model.Request) (model.Response, error) {
		return completion("ok"), nil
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

type updateCountingModel struct {
	generate func(context.Context, model.Request) (model.Response, error)
	count    func(context.Context, model.Request) (model.TokenCount, error)
}

func (*updateCountingModel) ModelID() string { return "test" }

func (m *updateCountingModel) Generate(ctx context.Context, request model.Request) (model.Response, error) {
	return m.generate(ctx, request)
}

func (m *updateCountingModel) CountInputTokens(ctx context.Context, request model.Request) (model.TokenCount, error) {
	return m.count(ctx, request)
}

func TestTurnConfigurationPinsCallbacksAndCounting(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	entered, release := make(chan struct{}), make(chan struct{})
	var order []string
	old, next := &updateCountingModel{}, &updateCountingModel{}
	clients := map[string]*updateCountingModel{"old": old, "next": next}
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
			SystemMetadata: func(c sdk.PromptContext) (string, error) {
				check(c.Agent)
				order = append(order, "metadata-"+name)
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
			OnEvent: []sdk.EventCallback{func(c sdk.EventContext) { check(c.Agent) }},
		}
	}
	for name, client := range clients {
		client.count = func(_ context.Context, request model.Request) (model.TokenCount, error) {
			order = append(order, "count-"+name)
			if !strings.Contains(request.SystemPrompt(), "<system-prompt>\n"+name+"\n") || request.Tools().Len() != 1 || request.Tools().At(0).Name() != name {
				t.Errorf("inconsistent %s counting request: %+v", name, request)
			}
			return model.TokenCount{Known: true, Tokens: 10, Model: name}, nil
		}
	}
	old.generate = func(c context.Context, _ model.Request) (model.Response, error) {
		order = append(order, "generate-old")
		if len(order) > 10 {
			return completion("old done"), nil
		}
		close(entered)
		select {
		case <-release:
			return batch(call("old-call", "old")), nil
		case <-c.Done():
			return model.Response{}, c.Err()
		}
	}
	next.generate = func(context.Context, model.Request) (model.Response, error) {
		order = append(order, "generate-next")
		return completion("done"), nil
	}
	session := mustSession(t, sdk.Agent{Name: "old", Parameters: agentctx.AgentParameters{Model: old, SystemPrompt: "old"}, Callbacks: callbacks("old"), Tools: []tool.Tool{tooltest.Fixture{Spec: spec("old"), Fn: func(c tool.Context, _ json.RawMessage) (json.RawMessage, error) {
		if c.Agent.Name != "old" || c.Agent.Parameters.Model != old {
			t.Errorf("tool observed replacement configuration: %+v", c.Agent)
		}
		order = append(order, "tool-old")
		return tool.Text("old result"), nil
	}}}})
	run, err := sdk.StartTaskForTest(session, "go")
	if err != nil {
		t.Fatal(err)
	}
	defer run.Cancel()
	awaitSignal(t, entered, "original model request")
	name := "next"
	var selected model.Model = next
	nextCallbacks := callbacks("next")
	nextTools := []tool.Tool{tooltest.Fixture{Spec: spec("next")}}
	queued, err := session.Update(ctx, sdk.AgentUpdate{Name: &name, Parameters: sdk.AgentParametersUpdate{Model: &selected, SystemPrompt: &name}, Tools: &nextTools, Callbacks: sdk.AgentCallbacksUpdate{Configure: &nextCallbacks.Configure, PrepareContext: &nextCallbacks.PrepareContext, SystemPrompt: &nextCallbacks.SystemPrompt, SystemMetadata: &nextCallbacks.SystemMetadata, BeforeModel: &nextCallbacks.BeforeModel, OnEvent: &nextCallbacks.OnEvent}})
	if err != nil {
		t.Fatal(err)
	}
	close(release)
	if _, err := run.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	nextTask, err := queued.Wait(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = nextTask.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	want := []string{"configure-old", "prepare-old", "prompt-old", "metadata-old", "before-old", "count-old", "generate-old", "tool-old", "configure-next", "prepare-next", "prompt-next", "metadata-next", "before-next", "count-next", "generate-next"}
	if !reflect.DeepEqual(order, want) {
		t.Fatalf("turn resolution/counting order: %v", order)
	}
}

func TestUpdateLoweredBudgetAppliesAtNextTurn(t *testing.T) {
	var session *sdk.Session
	modelCalls, toolCalls := 0, 0
	var queued *sdk.OperationHandle
	session = mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{MaxModelCalls: 3, Model: modelFunc(func(context.Context, model.Request) (model.Response, error) {
		modelCalls++
		if modelCalls == 2 {
			return completion("old task done"), nil
		}
		if modelCalls == 3 {
			return batch(call("blocked", "lower_budget")), nil
		}
		return batch(call("change-budget", "lower_budget")), nil
	})}, Tools: []tool.Tool{tooltest.Fixture{Spec: spec("lower_budget"), Fn: func(c tool.Context, _ json.RawMessage) (json.RawMessage, error) {
		toolCalls++
		limit := 1
		var err error
		queued, err = session.Update(c, sdk.AgentUpdate{Parameters: sdk.AgentParametersUpdate{MaxModelCalls: &limit}})
		return tool.Text("lowered"),
			err
	}}}})
	run, err := sdk.StartTaskForTest(session, "go")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	result, err := run.Wait(ctx)
	if !errors.Is(err, sdk.ErrModelCallLimit) {
		t.Fatal(err)
	}
	nextTask, err := queued.Wait(ctx)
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
	task, err := h.Wait(ctx)
	if err != nil || task == nil {
		return err
	}
	_, err = task.Wait(ctx)
	return err
}
