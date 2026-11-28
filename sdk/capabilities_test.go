package sdk_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"
)

func TestNamedCapabilitiesRetainDisabledCatalog(t *testing.T) {
	enabled := true
	calls := 0
	invoked := false
	s := mustSession(t, sdk.Agent{Tools: []tool.Tool{tooltest.Fixture{Spec: spec("echo"), Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) {
		invoked = true
		return tool.Text("executed"), nil
	}}}, Parameters: agentctx.AgentParameters{Model: modelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		calls++
		if (r.Tools().Len() == 1) != enabled {
			t.Errorf("tools=%d enabled=%v", r.Tools().Len(), enabled)
		}
		if enabled && !invoked {
			return batch(call("invoke", "echo")), nil
		}
		return completion("done"), nil
	})}})
	for _, state := range []bool{false, true} {
		enabled = state
		op, err := s.Update(t.Context(), sdk.AgentUpdate{Capabilities: sdk.CapabilityUpdate{Tools: map[string]bool{"echo": state}}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = op.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
		if !state {
			if _, err := s.StartTool("echo", json.RawMessage(`{}`)); err == nil {
				t.Fatal("disabled tool dispatch accepted")
			}
		}
		task, err := sdk.StartTaskForTest(s, "inspect")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = task.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 3 || !invoked {
		t.Fatalf("model calls=%d", calls)
	}
	op, err := s.Update(t.Context(), sdk.AgentUpdate{Capabilities: sdk.CapabilityUpdate{Tools: map[string]bool{"echo": false, "unknown": true}}})
	if err == nil {
		_, err = op.Wait(t.Context())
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
	cfg := sdk.SessionConfig{WorkingDir: t.TempDir(), Policy: sdk.CapabilityPolicy{Tools: sdk.NameRules{Allow: &allow, Deny: []string{"echo"}}}}
	root := &sdk.Agent{Tools: []tool.Tool{tooltest.Fixture{Spec: spec("echo")}}, Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) {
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
	op, err := s.Update(t.Context(), sdk.AgentUpdate{Capabilities: sdk.CapabilityUpdate{Tools: map[string]bool{"echo": true}}})
	if err == nil {
		_, err = op.Wait(t.Context())
	}
	if err == nil {
		t.Fatal("ceiling bypassed")
	}
}

func TestConfigureCannotBypassCapabilityPolicy(t *testing.T) {
	s := mustSession(t, sdk.Agent{Policy: sdk.CapabilityPolicy{Tools: sdk.NameRules{Deny: []string{"echo"}}}, Tools: []tool.Tool{tooltest.Fixture{Spec: spec("echo")}}, Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) {
		t.Error("forbidden configuration reached inference")
		return completion("bad"), nil
	})}, Callbacks: sdk.AgentCallbacks{Configure: func(sdk.ConfigurationContext) (sdk.AgentUpdate, error) {
		return sdk.AgentUpdate{Capabilities: sdk.CapabilityUpdate{Tools: map[string]bool{"echo": true}}}, nil
	}}})
	task, err := sdk.StartTaskForTest(s, "inspect")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = task.Wait(t.Context()); err == nil {
		t.Fatal("forbidden override accepted")
	}
}

func TestGeneratedCapabilityToolsRespectPolicy(t *testing.T) {
	m := modelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		for _, v := range r.Tools().All() {
			if v.Name() == "load_skill" || v.Name() == "spawn_agent" {
				t.Errorf("forbidden generated tool %s", v.Name())
			}
		}
		return completion("done"), nil
	})
	s := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}, Policy: sdk.CapabilityPolicy{Tools: sdk.NameRules{Deny: []string{"load_skill", "spawn_agent"}}}, Skills: []skill.Definition{{Name: "example", Description: "Example", Instructions: "Read the instructions."}}, Subagents: []*sdk.Agent{{Name: "child", Description: "Child", Parameters: agentctx.AgentParameters{Model: m}}}})
	task, err := sdk.StartTaskForTest(s, "inspect")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = task.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, _, err = sdk.SpawnForTest(s, "child", "inspect", sdk.SpawnOptions{}); err == nil {
		t.Fatal("disabled spawn dispatch accepted")
	}
}

func TestSessionPolicyAppliesToChildModelRequest(t *testing.T) {
	var calls atomic.Int32
	m := modelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		if strings.Contains(r.SystemPrompt(), "Agent definition: child") {
			calls.Add(1)
			if r.Tools().Len() != 0 {
				t.Errorf("child received denied tools")
			}
		}
		return completion("child"), nil
	})
	s, err := sdk.NewSession(t.Context(), &sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}, Subagents: []*sdk.Agent{{Name: "child", Description: "Child", Tools: []tool.Tool{tooltest.Fixture{Spec: spec("echo")}}, Parameters: agentctx.AgentParameters{Model: m}}}}, sdk.SessionConfig{WorkingDir: t.TempDir(), Policy: sdk.CapabilityPolicy{Tools: sdk.NameRules{Deny: []string{"echo"}}}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(context.Background())
	_, task, err := sdk.SpawnForTest(s, "child", "inspect", sdk.SpawnOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = task.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if calls.Load() < 1 {
		t.Fatal("child never ran")
	}
}

func TestNamedSkillAndSubagentSelections(t *testing.T) {
	m := modelFunc(func(context.Context, model.Request) (model.Response, error) { return completion("done"), nil })
	s := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}, Skills: []skill.Definition{{Name: "example", Description: "Example", Instructions: "Read the instructions."}}, Subagents: []*sdk.Agent{{Name: "child", Description: "Child", Parameters: agentctx.AgentParameters{Model: m}}}})
	for _, enabled := range []bool{false, true} {
		patch := sdk.CapabilityUpdate{Skills: map[string]bool{"example": enabled}, Subagents: map[string]bool{"child": enabled}}
		op, err := s.Update(t.Context(), sdk.AgentUpdate{Capabilities: patch})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = op.Wait(t.Context()); err != nil {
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
			_, task, err := sdk.SpawnForTest(s, "child", "run", sdk.SpawnOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = task.Wait(t.Context()); err != nil {
				t.Fatal(err)
			}
		} else {
			if _, _, err = sdk.SpawnForTest(s, "child", "run", sdk.SpawnOptions{}); err == nil {
				t.Fatal("disabled child spawned")
			}
		}
	}
}

func TestEmptyAllowlistAndUnknownDisable(t *testing.T) {
	empty := []string{}
	s := mustSession(t, sdk.Agent{Tools: []tool.Tool{tooltest.Fixture{Spec: spec("echo")}}, Policy: sdk.CapabilityPolicy{Tools: sdk.NameRules{Allow: &empty}}, Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) { return completion("done"), nil })}})
	if len(s.EffectiveDefinition().Tools) != 0 {
		t.Fatal("empty allowlist granted tool")
	}
	op, err := s.Update(t.Context(), sdk.AgentUpdate{Capabilities: sdk.CapabilityUpdate{Tools: map[string]bool{"missing": false}}})
	if err == nil {
		_, err = op.Wait(t.Context())
	}
	if err == nil {
		t.Fatal("unknown disable accepted")
	}
}

func TestDisabledDefinitionCanBeReused(t *testing.T) {
	m := modelFunc(func(context.Context, model.Request) (model.Response, error) { return completion("done"), nil })
	s := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}, Tools: []tool.Tool{tooltest.Fixture{Spec: spec("echo")}}, Capabilities: sdk.CapabilityUpdate{Tools: map[string]bool{"echo": false}}, Skills: []skill.Definition{{Name: "example", Description: "Example", Instructions: "Read the instructions."}}, Subagents: []*sdk.Agent{{Name: "child", Description: "Child", Parameters: agentctx.AgentParameters{Model: m}}}})
	next := mustSession(t, *s.Definition())
	if next.Capabilities().Tools["echo"] {
		t.Fatal("reused recipe reenabled tool")
	}
	op, err := next.Update(t.Context(), sdk.AgentUpdate{Capabilities: sdk.CapabilityUpdate{Tools: map[string]bool{"echo": true}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = op.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
}

type capabilityBoundTool struct{ tooltest.Fixture }

func (b capabilityBoundTool) BindAgent(*sdk.Session) tool.Tool { return b.Fixture }

func TestBoundToolWithDisabledChildren(t *testing.T) {
	m := modelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		for _, v := range r.Tools().All() {
			if v.Name() == "spawn_agent" {
				t.Error("spawn offered without selected children")
			}
		}
		return completion("done"), nil
	})
	s := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}, Tools: []tool.Tool{capabilityBoundTool{tooltest.Fixture{Spec: spec("bound")}}}, Capabilities: sdk.CapabilityUpdate{Tools: map[string]bool{"spawn_agent": true}, Subagents: map[string]bool{"child": false}}, Subagents: []*sdk.Agent{{Name: "child", Description: "Child", Parameters: agentctx.AgentParameters{Model: m}}}})
	task, err := sdk.StartTaskForTest(s, "inspect")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = task.Wait(t.Context()); err != nil {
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
	m := modelFunc(func(c context.Context, _ model.Request) (model.Response, error) {
		if calls.Add(1) == 1 {
			close(entered)
			select {
			case <-release:
			case <-c.Done():
				return model.Response{}, c.Err()
			}
		}
		return completion("done"), nil
	})
	child := &sdk.Agent{Name: "child", Description: "Registered helper", Parameters: agentctx.AgentParameters{Model: m}}
	s := mustSession(t, sdk.Agent{Subagents: []*sdk.Agent{child}, Parameters: agentctx.AgentParameters{Model: m}})
	task, err := sdk.StartTaskForTest(s, "Inspect")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	disable, err := s.Update(ctx, sdk.AgentUpdate{Capabilities: sdk.CapabilityUpdate{Subagents: map[string]bool{"child": false}}})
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
		if _, err = operation.Wait(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = task.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if s.Capabilities().Subagents["child"] {
		t.Fatal("replacement restored a stale enabled selection")
	}
	before := calls.Load()
	operation, err := s.Update(ctx, sdk.AgentUpdate{Subagents: &children, PreserveSubagentSelections: true, Capabilities: sdk.CapabilityUpdate{Subagents: map[string]bool{"child": true}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = operation.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if !s.Capabilities().Subagents["child"] || calls.Load() != before {
		t.Fatal("explicit selection did not override preserved state without inference")
	}
}
