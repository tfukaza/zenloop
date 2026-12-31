package tools_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/capability"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"

	"github.com/tfukaza/zenloop/sdk/internal/integration/testkit"
)

type identifyingAgentTool struct{}

func (identifyingAgentTool) Definition() tool.Definition {
	return tool.Definition{Name: "identity", Parameters: map[string]any{"type": "object", "properties": map[string]any{"value": map[string]any{"type": "string"}}, "required": []string{"value"}, "additionalProperties": false}, OutputSchema: tool.TextSchema()}
}
func (identifyingAgentTool) Execute(tool.Context, json.RawMessage) (tool.Result, error) {
	return tool.Result{}, errors.New("unbound tool")
}
func (identifyingAgentTool) ExecutionOptions() tool.ExecutionOptions {
	return tool.ExecutionOptions{Timeout: time.Minute}
}
func (t identifyingAgentTool) PrepareArguments(json.RawMessage) (tool.PreparedCall, error) {
	return tool.PreparedCall{Arguments: json.RawMessage(`{"value":"prepared"}`), Options: t.ExecutionOptions()}, nil
}
func (t identifyingAgentTool) BindAgent(agent *sdk.Session) tool.Tool {
	return tooltest.Fixture{Spec: t.Definition(), Fn: func(_ tool.Context, raw json.RawMessage) (json.RawMessage, error) {
		var args struct {
			Value string `json:"value"`
		}
		if err := tool.DecodeArguments(raw, &args); err != nil {
			return nil, err
		}
		return tool.Text(agent.ID() + ":" + args.Value), nil
	}}
}

func TestSharedAgentToolBindsIndependentTargetsAndPreservesPreparation(t *testing.T) {
	ready, release := make(chan struct{}, 2), make(chan struct{})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	client := testkit.ModelFunc(func(c context.Context, r model.Request) (model.Response, error) {
		switch r.Messages().Len() {
		case 1:
			ready <- struct{}{}
			select {
			case <-release:
			case <-c.Done():
				return model.Response{}, c.Err()
			}
			return testkit.Batch(model.NewToolCall(model.ToolCallInput{ID: "identity", Name: "identity", Arguments: json.RawMessage(`{"value":"wire"}`)})), nil
		case 3:
			results := r.Messages().At(2).ToolResults()
			if results.Len() != 1 || results.At(0).HasError() || testkit.ResultText(results.At(0)) != r.Messages().At(0).Text()+":prepared" {
				t.Errorf("binding or custom preparation lost: %+v", results)
				return model.Response{}, errors.New("wrong tool result")
			}
			return testkit.Completion("done"), nil
		default:
			return model.Response{}, fmt.Errorf("unexpected request with %d messages", r.Messages().Len())
		}
	})
	recipe := sdk.Agent{Parameters: agentctx.AgentParameters{Model: client}, Tools: []tool.Tool{identifyingAgentTool{}}}
	first, second := testkit.MustSession(t, recipe), testkit.MustSession(t, recipe)
	sessions := []*sdk.Session{first, second}
	for _, s := range sessions {
		if err := s.Start(s.ID()); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		select {
		case <-ready:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	close(release)
	for _, session := range sessions {
		result, err := session.Wait(ctx)
		if err != nil || result.ModelCalls != 2 || result.ToolCalls != 1 {
			t.Fatalf("result=%+v err=%v", result, err)
		}
	}
}

func TestCapabilityUpdatesKeepToolExecutionCostStable(t *testing.T) {
	payload := tool.Text(strings.Repeat("x", 1024))
	selected := tooltest.Fixture{Spec: testkit.Spec("echo"), Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) { return payload, nil }}
	session := testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) { return testkit.Completion("done"), nil })}, Tools: []tool.Tool{selected}})
	count := func() float64 {
		selected := session.Definition().Tools[0]
		return testing.AllocsPerRun(10, func() {
			data, err := selected.Execute(tool.Context{Context: t.Context()}, json.RawMessage(`{}`))
			if err != nil || string(data.Data) != string(payload) {
				t.Fatalf("data=%v err=%v", data, err)
			}
		})
	}
	before := count()
	for i := range 100 {
		patch := sdk.AgentUpdate{Skills: new([]skill.Definition{})}
		if i%2 == 1 {
			patch = sdk.AgentUpdate{Subagents: new([]*sdk.Agent{})}
		}
		if err := testkit.WaitUpdate(session, t.Context(), patch); err != nil {
			t.Fatal(err)
		}
	}
	if after := count(); after > before+5 {
		t.Fatalf("tool allocations grew after capability updates: %.0f -> %.0f", before, after)
	}
	snapshot := session.Definition()
	snapshot.Tools[0].Definition().OutputSchema["required"] = nil
	if err := testkit.WaitUpdate(session, t.Context(), sdk.AgentUpdate{Tools: &snapshot.Tools}); err != nil {
		t.Fatal(err)
	}
	if after := count(); after > before+5 {
		t.Fatalf("definition roundtrip added allocation layers: %.0f -> %.0f", before, after)
	}
}

func BenchmarkToolAfterCapabilityUpdates(b *testing.B) {
	for _, updates := range []int{0, 1, 10, 100} {
		b.Run(fmt.Sprintf("updates=%d", updates), func(b *testing.B) {
			payload := tool.Text(strings.Repeat("x", 32<<10))
			selected := tooltest.Fixture{Spec: testkit.Spec("echo"), Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) { return payload, nil }}
			session, err := sdk.NewSession(b.Context(), &sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) { return testkit.Completion("done"), nil })}, Tools: []tool.Tool{selected}}, sdk.SessionConfig{})
			if err != nil {
				b.Fatal(err)
			}
			b.Cleanup(func() { _ = session.Close(context.Background()) })
			for range updates {
				if err := testkit.WaitUpdate(session, b.Context(), sdk.AgentUpdate{Skills: new([]skill.Definition{})}); err != nil {
					b.Fatal(err)
				}
			}
			registered := session.Definition().Tools[0]
			ctx := tool.Context{Context: b.Context()}
			args := json.RawMessage(`{}`)
			b.ReportAllocs()
			for b.Loop() {
				if _, err := registered.Execute(ctx, args); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestToolArgumentsCannotMutateConversation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	const original = `{"value":1}`
	mutated, release := make(chan struct{}), make(chan struct{})
	var arguments json.RawMessage
	step := 0
	session := testkit.MustSession(t, sdk.Agent{

		Tools: []tool.Tool{tooltest.Fixture{
			Spec: testkit.Spec("mutate"),
			Fn: func(ctx tool.Context, args json.RawMessage) (json.RawMessage, error) {
				arguments = args
				copy(args, `{"value":9}`)
				close(mutated)
				select {
				case <-release:
					return tool.Text("done"), nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			},
		}}, Parameters: agentctx.AgentParameters{MaxModelCalls: 2,
			Model: testkit.ModelFunc(func(_ context.Context, request model.Request) (model.Response, error) {
				step++
				switch step {
				case 1:
					if request.Messages().Len() != 1 || request.Messages().At(0).Text() != "task" {
						t.Errorf("initial conversation: %+v", request.Messages())
					}
					return testkit.Batch(model.NewToolCall(model.ToolCallInput{ID: "edit-arguments", Name: "mutate", Arguments: json.RawMessage(original)})), nil
				case 2:
					if request.Messages().Len() != 3 || request.Messages().At(1).ToolCalls().Len() != 1 {
						t.Errorf("follow-up conversation: %+v", request.Messages())
						return testkit.Completion("done"), nil
					}
					if got := request.Messages().At(1).ToolCalls().At(0).Arguments().String(); got != original {
						t.Errorf("tool changed next request arguments: %s", got)
					}
					results := request.Messages().At(2).ToolResults()
					if results.Len() != 1 || results.At(0).CallID() != request.Messages().At(1).ToolCalls().At(0).ID() || request.Messages().At(1).ToolCalls().At(0).ProviderID() != "edit-arguments" || results.At(0).Name() != "mutate" || (results.At(0).HasError()) || testkit.ResultText(results.At(0)) != "done" {
						t.Errorf("tool result: %+v", results)
					}
				default:
					t.Errorf("unexpected model call %d", step)
				}
				return testkit.Completion("done"), nil
			})},
	})
	if err := session.Start("task"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(session.Stop)
	testkit.AwaitSignal(t, mutated, "tool argument mutation")
	history := session.History()
	if history.Len() != 2 || history.At(1).ToolCalls().Len() != 1 {
		t.Fatalf("active conversation: %+v", history)
	}
	if got := history.At(1).ToolCalls().At(0).Arguments().String(); got != original {
		t.Errorf("tool changed active history arguments: %s", got)
	}
	close(release)
	if _, err := session.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	copy(arguments, `{"value":7}`)
	if got := session.History().At(1).ToolCalls().At(0).Arguments().String(); got != original {
		t.Errorf("retained tool arguments changed history after completion: %s", got)
	}
	if step != 2 {
		t.Errorf("model calls: got %d, want 2", step)
	}
}

type identifiedModel struct {
	id       string
	generate func(context.Context, model.Request) (model.Response, error)
}

func (m identifiedModel) ModelID() string { return m.id }
func (m identifiedModel) Generate(c context.Context, r model.Request) (model.Response, error) {
	return m.generate(c, r)
}
func (m identifiedModel) CountInputTokens(_ context.Context, r model.Request) (model.TokenCount, error) {
	return model.TokenCount{Known: true, Tokens: 10, Model: m.id}, nil
}

func TestDescriptionsRefreshWithTurnModel(t *testing.T) {
	calls, requests := 0, 0
	dynamic := tooltest.Fixture{Spec: tool.Definition{Name: "dynamic", Description: "fallback", Parameters: map[string]any{"type": "object"}, OutputSchema: tool.TextSchema(), Callbacks: tool.Callbacks{Describe: func(c tool.DescriptionContext) (string, error) {
		calls++
		if c.Agent.Name != "agent" || c.Agent.Session == nil {
			return "", fmt.Errorf("missing agent context")
		}
		return "current <" + c.Agent.Parameters.Model.ModelID() + ">", nil
	}}}, Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) { return tool.Text("tool result"), nil }}
	check := func(id string, r model.Request) error {
		requests++
		if calls != requests {
			return fmt.Errorf("description resolved %d times for %d requests", calls, requests)
		}
		if r.Tools().Len() != 1 || r.Tools().At(0).Description() != "current <"+id+">" {
			return fmt.Errorf("roster=%+v", r.Tools())
		}
		if strings.Contains(r.SystemPrompt(), r.Tools().At(0).Description()) {
			return fmt.Errorf("dynamic description entered stable guidance")
		}
		return nil
	}
	second := identifiedModel{id: "claude-test", generate: func(_ context.Context, r model.Request) (model.Response, error) {
		if err := check("claude-test", r); err != nil {
			return model.Response{}, err
		}
		if r.Messages().Len() != 3 || r.Messages().At(1).ToolCalls().At(0).Name() != "dynamic" || r.Messages().At(2).ToolResults().At(0).Data().String() != string(tool.Text("tool result")) {
			return model.Response{}, fmt.Errorf("history lost: %+v", r.Messages())
		}
		return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"}), StopReason: model.Complete}, nil
	}}
	first := identifiedModel{id: "gpt-5-test", generate: func(_ context.Context, r model.Request) (model.Response, error) {
		if err := check("gpt-5-test", r); err != nil {
			return model.Response{}, err
		}
		return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "call", Name: "dynamic", Arguments: json.RawMessage(`{}`)})}}), StopReason: model.ToolCalls}, nil
	}}
	session, ctx := testkit.NewPromptSession(t, t.TempDir(), sdk.Agent{Name: "agent", Parameters: agentctx.AgentParameters{Model: first}, Tools: []tool.Tool{dynamic}, Callbacks: sdk.AgentCallbacks{
		Configure: func(c sdk.ConfigurationContext) (sdk.AgentUpdate, error) {
			if c.ModelCall == 2 {
				var m model.Model = second
				return sdk.AgentUpdate{Parameters: sdk.AgentParametersUpdate{Model: &m}}, nil
			}
			return sdk.AgentUpdate{}, nil
		},
		BeforeModel: []sdk.BeforeModelCallback{func(c sdk.ModelRequestContext) error { _, err := c.Request.TokenCount(c); return err }},
	}})
	// Inspect and reconfigure through the public recipe to exercise callback retention.
	recipe := session.Definition()
	if recipe.Tools[0].Definition().Callbacks.Describe == nil {
		t.Fatal("recipe lost callback")
	}
	queued, err := session.Update(ctx, sdk.AgentUpdate{Tools: &recipe.Tools})
	if err != nil {
		t.Fatal(err)
	}
	err = queued.Wait(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := session.Start("exercise descriptions"); err != nil {
		t.Fatal(err)
	}
	if _, err := session.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if calls != 2 || requests != 2 {
		t.Fatalf("calls=%d requests=%d", calls, requests)
	}
}

func TestDescriptionErrorPreventsGeneration(t *testing.T) {
	failure := errors.New("bad description")
	generated := 0
	session, ctx := testkit.NewPromptSession(t, t.TempDir(), sdk.Agent{Parameters: agentctx.AgentParameters{Model: identifiedModel{id: "test", generate: func(context.Context, model.Request) (model.Response, error) {
		generated++
		return model.Response{}, errors.New("unexpected generation")
	}}}, Tools: []tool.Tool{tooltest.Fixture{Spec: tool.Definition{Name: "broken", Parameters: map[string]any{"type": "object"}, OutputSchema: tool.TextSchema(), Callbacks: tool.Callbacks{Describe: func(tool.DescriptionContext) (string, error) { return "", failure }}}}}})
	if err := session.Start("go"); err != nil {
		t.Fatal(err)
	}
	if _, err := session.Wait(ctx); !errors.Is(err, failure) {
		t.Fatalf("error=%v", err)
	}
	if generated != 0 {
		t.Fatalf("generated %d times", generated)
	}
}

func TestDescriptionContextUsesEachAgentsModel(t *testing.T) {
	shared := tooltest.Fixture{Spec: tool.Definition{Name: "dynamic", Parameters: map[string]any{"type": "object"}, OutputSchema: tool.TextSchema(), Callbacks: tool.Callbacks{Describe: func(c tool.DescriptionContext) (string, error) {
		return c.Agent.Name + ":" + c.Agent.Parameters.Model.ModelID(), nil
	}}}}
	client := func(name, id string) model.Model {
		return identifiedModel{id: id, generate: func(_ context.Context, r model.Request) (model.Response, error) {
			want := name + ":" + id

			if r.Tools().Len() == 0 || r.Tools().At(0).Description() != want || strings.Contains(r.SystemPrompt(), want) {
				return model.Response{}, fmt.Errorf("wrong %s description: %+v", name, r.Tools())
			}
			return testkit.Completion(name), nil
		}}
	}
	child := &sdk.Agent{Name: "child", Description: "Child agent", Parameters: agentctx.AgentParameters{Model: client("child", "claude")}, Tools: []tool.Tool{shared}}
	session, ctx := testkit.NewPromptSession(t, t.TempDir(), sdk.Agent{Name: "root", Parameters: agentctx.AgentParameters{Model: client("root", "gpt-5")}, Tools: []tool.Tool{shared}, Subagents: []*sdk.Agent{child}})
	if err := session.Start("go"); err != nil {
		t.Fatal(err)
	}
	if _, err := session.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	childSession := testkit.StartChild(t, session, "child", "go")
	if _, err := childSession.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if err := session.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestNamedCapabilitiesRetainDisabledCatalog(t *testing.T) {
	enabled := true
	calls := 0
	invoked := false
	s := testkit.MustSession(t, sdk.Agent{Tools: []tool.Tool{tooltest.Fixture{Spec: testkit.Spec("echo"), Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) {
		invoked = true
		return tool.Text("executed"), nil
	}}}, Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		calls++
		if (r.Tools().Len() == 1) != enabled {
			t.Errorf("tools=%d enabled=%v", r.Tools().Len(), enabled)
		}
		if enabled && !invoked {
			return testkit.Batch(testkit.Call("invoke", "echo")), nil
		}
		return testkit.Completion("done"), nil
	})}})
	for _, state := range []bool{false, true} {
		enabled = state
		op, err := s.Update(t.Context(), sdk.AgentUpdate{Capabilities: capability.Update{Tools: map[string]bool{"echo": state}}})
		if err != nil {
			t.Fatal(err)
		}
		if err = op.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
		if !state {
			if _, err := s.StartTool("echo", json.RawMessage(`{}`)); err == nil {
				t.Fatal("disabled tool dispatch accepted")
			}
		}
		if err := s.Start("inspect"); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 3 || !invoked {
		t.Fatalf("model calls=%d", calls)
	}
	op, err := s.Update(t.Context(), sdk.AgentUpdate{Capabilities: capability.Update{Tools: map[string]bool{"echo": false, "unknown": true}}})
	if err == nil {
		err = op.Wait(t.Context())
	}
	if err == nil {
		t.Fatal("unknown accepted")
	}
	if len(s.EffectiveDefinition().Tools) != 1 {
		t.Fatal("invalid patch partially applied")
	}
}

func TestSessionCapabilityCeiling(t *testing.T) {
	allow := []string{"echo"}
	cfg := sdk.SessionConfig{WorkingDir: t.TempDir(), Policy: capability.Policy{Tools: capability.Rules{Allow: &allow, Deny: []string{"echo"}}}}
	root := &sdk.Agent{Tools: []tool.Tool{tooltest.Fixture{Spec: testkit.Spec("echo")}}, Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) {
		t.Fatal("unexpected inference")
		return model.Response{}, nil
	})}}
	s, err := sdk.NewSession(t.Context(), root, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(context.Background())
	if len(s.EffectiveDefinition().Tools) != 0 {
		t.Fatal("denied tool enabled")
	}
	allow[0] = "other"
	op, err := s.Update(t.Context(), sdk.AgentUpdate{Capabilities: capability.Update{Tools: map[string]bool{"echo": true}}})
	if err == nil {
		err = op.Wait(t.Context())
	}
	if err == nil {
		t.Fatal("ceiling bypassed")
	}
}

func TestConfigureCannotBypassCapabilityPolicy(t *testing.T) {
	s := testkit.MustSession(t, sdk.Agent{Policy: capability.Policy{Tools: capability.Rules{Deny: []string{"echo"}}}, Tools: []tool.Tool{tooltest.Fixture{Spec: testkit.Spec("echo")}}, Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) {
		t.Error("forbidden configuration reached inference")
		return testkit.Completion("bad"), nil
	})}, Callbacks: sdk.AgentCallbacks{Configure: func(sdk.ConfigurationContext) (sdk.AgentUpdate, error) {
		return sdk.AgentUpdate{Capabilities: capability.Update{Tools: map[string]bool{"echo": true}}}, nil
	}}})
	if err := s.Start("inspect"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Wait(t.Context()); err == nil {
		t.Fatal("forbidden override accepted")
	}
}

func TestGeneratedCapabilityToolsRespectPolicy(t *testing.T) {
	m := testkit.ModelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		for _, v := range r.Tools().All() {
			if v.Name() == "load_skill" || v.Name() == "spawn_agent" {
				t.Errorf("forbidden generated tool %s", v.Name())
			}
		}
		return testkit.Completion("done"), nil
	})
	s := testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}, Policy: capability.Policy{Tools: capability.Rules{Deny: []string{"load_skill", "spawn_agent"}}}, Skills: []skill.Definition{{Name: "example", Description: "Example", Instructions: "Read the instructions."}}, Subagents: []*sdk.Agent{{Name: "child", Description: "Child", Parameters: agentctx.AgentParameters{Model: m}}}})
	if err := s.Start("inspect"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PrepareChildren(sdk.SpawnRequest{Name: "child", Instruction: "inspect"}); err != nil {
		t.Fatalf("host preparation depends on availability of the model tool: %v", err)
	}
}

func TestSessionPolicyAppliesToChildModelRequest(t *testing.T) {
	var calls atomic.Int32
	m := testkit.ModelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		if testkit.RuntimeTextIn(r, "Definition name: child.") {
			calls.Add(1)
			if r.Tools().Len() != 0 {
				t.Errorf("child received denied tools")
			}
		}
		return testkit.Completion("child"), nil
	})
	s, err := sdk.NewSession(t.Context(), &sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}, Subagents: []*sdk.Agent{{Name: "child", Description: "Child", Tools: []tool.Tool{tooltest.Fixture{Spec: testkit.Spec("echo")}}, Parameters: agentctx.AgentParameters{Model: m, SystemPromptSections: []string{"identity"}}}}}, sdk.SessionConfig{WorkingDir: t.TempDir(), Policy: capability.Policy{Tools: capability.Rules{Deny: []string{"echo"}}}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(context.Background())
	childSession := testkit.StartChild(t, s, "child", "inspect")
	if _, err = childSession.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if calls.Load() < 1 {
		t.Fatal("child never ran")
	}
}

func TestNamedSkillAndSubagentSelections(t *testing.T) {
	m := testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) { return testkit.Completion("done"), nil })
	s := testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}, Skills: []skill.Definition{{Name: "example", Description: "Example", Instructions: "Read the instructions."}}, Subagents: []*sdk.Agent{{Name: "child", Description: "Child", Parameters: agentctx.AgentParameters{Model: m}}}})
	for _, enabled := range []bool{false, true} {
		patch := capability.Update{Skills: map[string]bool{"example": enabled}, Subagents: map[string]bool{"child": enabled}}
		op, err := s.Update(t.Context(), sdk.AgentUpdate{Capabilities: patch})
		if err != nil {
			t.Fatal(err)
		}
		if err = op.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
		got := s.Capabilities()
		if got.Skills["example"] != enabled || got.Subagents["child"] != enabled {
			t.Fatalf("selections=%+v", got)
		}
		got.Skills["example"] = !enabled
		if s.Capabilities().Skills["example"] != enabled {
			t.Fatal("snapshot mutated agent")
		}
		if enabled {
			childSession := testkit.StartChild(t, s, "child", "run")
			if _, err = childSession.Wait(t.Context()); err != nil {
				t.Fatal(err)
			}
		} else {
			if _, err = s.PrepareChildren(sdk.SpawnRequest{Name: "child", Instruction: "run"}); err == nil || !strings.Contains(err.Error(), `unknown subagent "child"`) {
				t.Fatalf("disabled child prepared: %v", err)
			}
		}
	}
}

func TestEmptyAllowlistAndUnknownDisable(t *testing.T) {
	empty := []string{}
	s := testkit.MustSession(t, sdk.Agent{Tools: []tool.Tool{tooltest.Fixture{Spec: testkit.Spec("echo")}}, Policy: capability.Policy{Tools: capability.Rules{Allow: &empty}}, Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) { return testkit.Completion("done"), nil })}})
	if len(s.EffectiveDefinition().Tools) != 0 {
		t.Fatal("empty allowlist granted tool")
	}
	op, err := s.Update(t.Context(), sdk.AgentUpdate{Capabilities: capability.Update{Tools: map[string]bool{"missing": false}}})
	if err == nil {
		err = op.Wait(t.Context())
	}
	if err == nil {
		t.Fatal("unknown disable accepted")
	}
}

func TestDisabledDefinitionCanBeReused(t *testing.T) {
	m := testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) { return testkit.Completion("done"), nil })
	s := testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}, Tools: []tool.Tool{tooltest.Fixture{Spec: testkit.Spec("echo")}}, Capabilities: capability.Update{Tools: map[string]bool{"echo": false}}, Skills: []skill.Definition{{Name: "example", Description: "Example", Instructions: "Read the instructions."}}, Subagents: []*sdk.Agent{{Name: "child", Description: "Child", Parameters: agentctx.AgentParameters{Model: m}}}})
	next := testkit.MustSession(t, *s.Definition())
	if next.Capabilities().Tools["echo"] {
		t.Fatal("reused recipe reenabled tool")
	}
	op, err := next.Update(t.Context(), sdk.AgentUpdate{Capabilities: capability.Update{Tools: map[string]bool{"echo": true}}})
	if err != nil {
		t.Fatal(err)
	}
	if err = op.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
}

type capabilityBoundTool struct{ tooltest.Fixture }

func (b capabilityBoundTool) BindAgent(*sdk.Session) tool.Tool { return b.Fixture }

func TestBoundToolWithDisabledChildren(t *testing.T) {
	m := testkit.ModelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		for _, v := range r.Tools().All() {
			if v.Name() == "spawn_agent" {
				t.Error("spawn offered without selected children")
			}
		}
		return testkit.Completion("done"), nil
	})
	s := testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}, Tools: []tool.Tool{capabilityBoundTool{tooltest.Fixture{Spec: testkit.Spec("bound")}}}, Capabilities: capability.Update{Tools: map[string]bool{"spawn_agent": true}, Subagents: map[string]bool{"child": false}}, Subagents: []*sdk.Agent{{Name: "child", Description: "Child", Parameters: agentctx.AgentParameters{Model: m}}}})
	if err := s.Start("inspect"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestCatalogReplacementPreservesLiveSubagentSelection(t *testing.T) {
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
	var calls atomic.Int32
	m := testkit.ModelFunc(func(c context.Context, _ model.Request) (model.Response, error) {
		if calls.Add(1) == 1 {
			close(entered)
			select {
			case <-release:
			case <-c.Done():
				return model.Response{}, c.Err()
			}
		}
		return testkit.Completion("done"), nil
	})
	child := &sdk.Agent{Name: "child", Description: "Registered helper", Parameters: agentctx.AgentParameters{Model: m}}
	s := testkit.MustSession(t, sdk.Agent{Subagents: []*sdk.Agent{child}, Parameters: agentctx.AgentParameters{Model: m}})
	if err := s.Start("Inspect"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	disable, err := s.Update(ctx, sdk.AgentUpdate{Capabilities: capability.Update{Subagents: map[string]bool{"child": false}}})
	if err != nil {
		t.Fatal(err)
	}
	children := []*sdk.Agent{child}
	replace, err := s.Update(ctx, sdk.AgentUpdate{Subagents: &children, PreserveSubagentSelections: true})
	if err != nil {
		t.Fatal(err)
	}
	close(release)
	for _, operation := range []*sdk.OperationHandle{disable, replace} {
		if err = operation.Wait(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if s.Capabilities().Subagents["child"] {
		t.Fatal("replacement restored a stale enabled selection")
	}
	before := calls.Load()
	operation, err := s.Update(ctx, sdk.AgentUpdate{Subagents: &children, PreserveSubagentSelections: true, Capabilities: capability.Update{Subagents: map[string]bool{"child": true}}})
	if err != nil {
		t.Fatal(err)
	}
	if err = operation.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if !s.Capabilities().Subagents["child"] || calls.Load() != before {
		t.Fatal("explicit selection did not override preserved state without inference")
	}
}

func payloadRound(tb testing.TB, dir, text string, prepareDuringCall, inspect bool) {
	tb.Helper()
	native := model.NewReplay("fake", "fake", "local", []model.JSON{model.NewJSON([]byte(`{ "future":9007199254740993 }`))})
	input := model.MessageInput{Role: model.Assistant, Text: text, Reasoning: []string{"reason"}, Replay: native, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "native-call", Name: "echo", Arguments: []byte(`{}`)})}}
	var prepared model.Message
	if !prepareDuringCall {
		prepared = model.NewMessage(input)
	}
	calls := 0
	m := testkit.ModelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		calls++
		switch calls {
		case 1:
			if r.Messages().Len() != 1 || r.Messages().At(0).Text() != "work" {
				return model.Response{}, errors.New("unexpected initial request")
			}
			message := prepared
			if prepareDuringCall {
				message = model.NewMessage(input)
			}
			return model.Response{Message: message, StopReason: model.ToolCalls}, nil
		case 2:
			if r.Messages().Len() != 3 {
				return model.Response{}, errors.New("wrong round history")
			}
			got := r.Messages().At(1)
			call := got.ToolCalls().At(0)
			result := r.Messages().At(2).ToolResults().At(0)
			if call.ID() == "native-call" || call.ProviderID() != "native-call" || result.CallID() != call.ID() || result.HasError() || !got.Replay().Equal(native) || got.Reasoning().At(0) != "reason" {
				return model.Response{}, errors.New("normalization changed payload or correlation")
			}
			if inspect && got.Text() != text {
				return model.Response{}, errors.New("normalization changed text")
			}
			return testkit.Completion("done"), nil
		default:
			return model.Response{}, errors.New("extra model request")
		}
	})
	executable := tooltest.Fixture{Spec: testkit.Spec("echo"), Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) { return tool.Text("ok"), nil }}
	s, err := sdk.NewSession(tb.Context(), &sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}, Tools: []tool.Tool{executable}}, sdk.SessionConfig{WorkingDir: dir})
	if err != nil {
		tb.Fatal(err)
	}
	defer func() {
		if err := s.Close(context.Background()); err != nil {
			tb.Error(err)
		}
	}()
	if err := s.Start("work"); err != nil {
		tb.Fatal(err)
	}
	out, err := s.Wait(tb.Context())
	if err != nil || out.Text != "done" || calls != 2 {
		tb.Fatalf("round failed: %v calls=%d", err, calls)
	}
}

func TestToolIdentityPreservesEscapedPayload(t *testing.T) {
	for _, text := range []string{"before\n\"\\中文", "\xff\n"} {
		payloadRound(t, t.TempDir(), text, false, true)
	}
}

// Includes message preparation, complete session/tool round, and session close.
func BenchmarkLargePayloadRound(b *testing.B) {
	for _, mib := range []int{4, 16} {
		text := strings.Repeat("source\n\"code\\中文", mib*(1<<20)/len("source\n\"code\\中文"))
		b.Run(fmt.Sprintf("%dMiB", mib), func(b *testing.B) {
			dir := b.TempDir()
			payloadRound(b, dir, text, true, true)
			b.ReportAllocs()
			for b.Loop() {
				payloadRound(b, dir, text, true, false)
			}
		})
	}
}
