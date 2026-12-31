package agent_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"

	"github.com/tfukaza/zenloop/sdk/internal/integration/testkit"
)

func TestStaticPromptAndCallbackPrecedence(t *testing.T) {
	wantErr := errors.New("prompt rejected")
	for _, tc := range []struct {
		name     string
		callback sdk.SystemPromptCallback
		want     string
		err      error
	}{
		{name: "static", want: "static guidance"},
		{name: "callback", callback: func(sdk.PromptContext) (string, error) { return "dynamic guidance", nil }, want: "dynamic guidance"},
		{name: "empty callback", callback: func(sdk.PromptContext) (string, error) { return "", nil }},
		{name: "callback error", callback: func(sdk.PromptContext) (string, error) { return "ignored", wantErr }, err: wantErr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			definition := sdk.Agent{
				Parameters: agentctx.AgentParameters{SystemPrompt: "static guidance", Model: testkit.ModelFunc(func(_ context.Context, req model.Request) (model.Response, error) {
					calls++
					if calls != 1 {
						return model.Response{}, fmt.Errorf("extra model request %d", calls)
					}
					sections, err := testkit.PromptSections(req.SystemPrompt())
					if err != nil {
						return model.Response{}, err
					}
					if strings.TrimSpace(sections["system-prompt"]) != tc.want {
						return model.Response{}, fmt.Errorf("guidance: %q", sections["system-prompt"])
					}
					if req.Messages().Len() != 1 || req.Messages().At(0).Role() != model.User || req.Messages().At(0).Text() != "task" {
						return model.Response{}, fmt.Errorf("guidance leaked into history: %+v", req.Messages())
					}
					return testkit.Completion("done"), nil
				})},
				Callbacks: sdk.AgentCallbacks{SystemPrompt: tc.callback},
			}
			session := testkit.MustSession(t, definition)
			_, err := testkit.Run(session, t.Context(), "task")
			if !errors.Is(err, tc.err) {
				t.Fatalf("run error: %v; want %v", err, tc.err)
			}
			wantCalls := 1
			if tc.err != nil {
				wantCalls = 0
			}
			if calls != wantCalls {
				t.Fatalf("model calls: %d; want %d", calls, wantCalls)
			}
		})
	}
}

func TestDefinitionIsSnapshottedAtConstruction(t *testing.T) {
	dir := t.TempDir()
	testkit.WriteResourceFile(t, dir, "original/SKILL.md", "INITIAL CONTENT")
	originalTool := testkit.Spec("original_tool")
	originalTool.Parameters["properties"] = map[string]any{"value": map[string]any{"type": "string"}}
	tools := []tool.Tool{tooltest.Fixture{Spec: originalTool, Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) {
		return tool.Text("original tool result"), nil
	}}}
	skills := []skill.Definition{{Name: "original-skill", Description: "Original skill description", Path: "original/SKILL.md"}}
	calls := 0
	originalModel := testkit.ModelFunc(func(_ context.Context, req model.Request) (model.Response, error) {
		calls++
		if calls > 4 {
			return model.Response{}, errors.New("unexpected model request")
		}
		sections, err := testkit.PromptSections(req.SystemPrompt())
		if err != nil {
			return model.Response{}, err
		}
		if strings.TrimSpace(sections["system-prompt"]) != "original guidance" || strings.Contains(req.SystemPrompt(), "Original skill description") || strings.Contains(req.SystemPrompt(), "replacement") {
			return model.Response{}, fmt.Errorf("changed capabilities or guidance: %s", req.SystemPrompt())
		}
		if req.Tools().Len() != 2 || req.Tools().At(0).Name() != "original_tool" || req.Tools().At(1).Name() != "load_skill" {
			return model.Response{}, fmt.Errorf("changed tools: %+v", req.Tools())
		}
		var schema map[string]any
		if err := req.Tools().At(0).Parameters().Decode(&schema); err != nil {
			return model.Response{}, err
		}
		property := schema["properties"].(map[string]any)["value"].(map[string]any)
		if property["type"] != "string" {
			return model.Response{}, fmt.Errorf("changed tool schema: %+v", property)
		}
		if calls%2 == 1 {
			return testkit.Batch(testkit.Call("tool", "original_tool"), model.NewToolCall(model.ToolCallInput{ID: "skill", Name: "load_skill", Arguments: json.RawMessage(`{"name":"original-skill"}`)})), nil
		}
		results := req.Messages().At(req.Messages().Len() - 1).ToolResults()
		if results.Len() != 2 || (results.At(0).HasError()) || testkit.ResultText(results.At(0)) != "original tool result" || (results.At(1).HasError()) || !strings.HasSuffix(testkit.ResultText(results.At(1)), "ORIGINAL FILE CONTENT") {
			return model.Response{}, fmt.Errorf("changed selections: %+v", results)
		}
		return testkit.Completion("done"), nil
	})
	definition := &sdk.Agent{Name: "original", Description: "Original agent", Parameters: agentctx.AgentParameters{Model: originalModel, SystemPrompt: "original guidance", MaxModelCalls: 4}, Tools: tools, Skills: skills}
	definition.Callbacks.SystemPrompt = func(ctx sdk.PromptContext) (string, error) {
		if ctx.Agent.Name != "original" || ctx.Agent.Description != "Original agent" || ctx.Agent.Parameters.MaxModelCalls != 4 {
			return "", fmt.Errorf("changed callback snapshot: %+v", ctx.Agent)
		}
		guidance := ctx.Agent.Parameters.SystemPrompt
		ctx.Agent.Name = "replacement"
		ctx.Agent.Parameters.SystemPrompt = "replacement"
		ctx.Agent.Parameters.MaxModelCalls = 1
		return guidance, nil
	}
	session, err := sdk.NewSession(t.Context(), definition, sdk.SessionConfig{WorkingDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := session.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	// Contents remain live after membership has been snapshotted.
	if err := os.WriteFile(filepath.Join(dir, "original", "SKILL.md"), []byte("ORIGINAL FILE CONTENT"), 0600); err != nil {
		t.Fatal(err)
	}
	replacement := testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) {
		return model.Response{}, errors.New("replacement model invoked")
	})
	definition.Name = "replacement"
	definition.Description = "replacement"
	definition.Parameters = agentctx.AgentParameters{Model: replacement, SystemPrompt: "replacement", MaxModelCalls: 1}
	definition.Callbacks.SystemPrompt = func(sdk.PromptContext) (string, error) { return "", errors.New("replacement callback invoked") }
	tools[0] = tooltest.Fixture{Spec: testkit.Spec("replacement")}
	originalTool.Parameters["properties"].(map[string]any)["value"].(map[string]any)["type"] = "integer"
	skills[0] = skill.Definition{Name: "replacement", Description: "replacement", Path: "replacement/SKILL.md"}
	parameters := session.Parameters()
	parameters.Model = replacement
	parameters.MaxModelCalls = 1
	snapshot := session.Snapshot()
	snapshot.Name = "replacement"
	snapshot.Parameters.SystemPrompt = "replacement"
	for range 2 {
		result, err := testkit.Run(session, t.Context(), "task")
		if err != nil || result.Text != "done" {
			t.Fatalf("run: %+v, %v", result, err)
		}
	}
	snapshot = session.Snapshot()
	if session.Name() != "original" || session.Description() != "Original agent" || snapshot.Name != "original" || snapshot.Description != "Original agent" || snapshot.Parameters.SystemPrompt != "original guidance" || snapshot.Parameters.MaxModelCalls != 4 || calls != 4 {
		t.Fatalf("changed retained metadata: %+v, calls %d", snapshot, calls)
	}
}

func TestSessionRequiresRootAndModel(t *testing.T) {
	for _, root := range []*sdk.Agent{nil, {}} {
		session, err := sdk.NewSession(t.Context(), root, sdk.SessionConfig{WorkingDir: t.TempDir()})
		if err == nil {
			_ = session.Close(context.Background())
			t.Fatal("missing root/model accepted")
		}
		var configErr *sdk.ConfigError
		if !errors.As(err, &configErr) {
			t.Fatalf("error: %v", err)
		}
	}
}

func TestSessionRejectsCanceledBackend(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	definition := &sdk.Agent{Parameters: agentctx.AgentParameters{
		Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) {
			t.Error("model called during construction")
			return testkit.Completion("unexpected"), nil
		}),
	}}
	session, err := sdk.NewSession(ctx, definition, sdk.SessionConfig{WorkingDir: t.TempDir()})
	if session != nil {
		_ = session.Close(context.Background())
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("construction error: %v; want context.Canceled", err)
	}
	var configErr *sdk.ConfigError
	if !errors.As(err, &configErr) {
		t.Fatalf("construction error: %v; want ConfigError", err)
	}
}

func TestClientRegistryInheritanceAndSnapshots(t *testing.T) {
	client, _ := openai.NewClient(openai.ClientConfig{Connection: provider.EnvironmentConnection()})
	first, _ := model.NewClientSet(map[string]model.Client{"first": client})
	second, _ := model.NewClientSet(map[string]model.Client{"second": client})
	empty, _ := model.NewClientSet(nil)
	fake := testkit.ModelFunc(func(_ context.Context, _ model.Request) (model.Response, error) {
		return testkit.Completion("done"), nil
	})
	leaf := &sdk.Agent{Name: "leaf", Description: "shared recipe", Parameters: agentctx.AgentParameters{Model: fake}}
	root := sdk.Agent{Name: "root", Clients: first, Parameters: agentctx.AgentParameters{Model: fake}, Subagents: []*sdk.Agent{
		{Name: "left", Description: "first registry", Parameters: agentctx.AgentParameters{Model: fake}, Subagents: []*sdk.Agent{leaf}},
		{Name: "right", Description: "second registry", Clients: second, Parameters: agentctx.AgentParameters{Model: fake}, Subagents: []*sdk.Agent{leaf}},
		{Name: "empty", Description: "explicit empty", Clients: empty, Parameters: agentctx.AgentParameters{Model: fake}},
	}}
	root.Callbacks.Configure = func(c sdk.ConfigurationContext) (sdk.AgentUpdate, error) {
		if c.Clients() != first || c.Definition.Clients != first {
			t.Error("configure lost invoking registry")
		}
		return sdk.AgentUpdate{}, nil
	}
	session := testkit.MustSession(t, root)
	snapshot := session.Definition()
	if session.Clients() != first || snapshot.Subagents[0].Subagents[0].Clients != first || snapshot.Subagents[1].Subagents[0].Clients != second || snapshot.Subagents[2].Clients != empty {
		t.Fatal("client inheritance mixed shared recipes")
	}
	snapshot.Clients = empty
	if session.Clients() != first {
		t.Fatal("recipe snapshot changed session registry")
	}
	if (tool.Context{Agent: &agentctx.Agent{ClientSet: first}}).Clients() != first {
		t.Fatal("tool context lost registry")
	}
	parents, err := session.PrepareChildren(sdk.SpawnRequest{Name: "left", Instruction: "left"}, sdk.SpawnRequest{Name: "right", Instruction: "right"})
	if err != nil {
		t.Fatal(err)
	}
	left, err := parents[0].PrepareChildren(sdk.SpawnRequest{Name: "leaf", Instruction: "leaf"})
	if err != nil {
		t.Fatal(err)
	}
	right, err := parents[1].PrepareChildren(sdk.SpawnRequest{Name: "leaf", Instruction: "leaf"})
	if err != nil {
		t.Fatal(err)
	}
	if left[0].Clients() != first || right[0].Clients() != second {
		t.Fatal("spawn lost registry")
	}
	if err := session.Start("hello"); err != nil {
		t.Fatal(err)
	}
	if _, err := session.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}

}

func TestToolReceivesInvokingClientRegistry(t *testing.T) {
	client, _ := openai.NewClient(openai.ClientConfig{Connection: provider.EnvironmentConnection()})
	clients, _ := model.NewClientSet(map[string]model.Client{"company": client})
	observed := make(chan *model.ClientSet, 1)
	session := testkit.MustSession(t, sdk.Agent{Clients: clients, Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		if r.Messages().Len() == 1 {
			return testkit.Batch(testkit.Call("inspect-call", "inspect")), nil
		}
		return testkit.Completion("done"), nil
	})}, Tools: []tool.Tool{tooltest.Fixture{Spec: testkit.Spec("inspect"), Fn: func(c tool.Context, _ json.RawMessage) (json.RawMessage, error) {
		observed <- c.Clients()
		return tool.Text("done"), nil
	}}}})
	if err := session.Start("inspect registry"); err != nil {
		t.Fatal(err)
	}
	if _, err := session.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}

	select {
	case got := <-observed:
		if got != clients {
			t.Fatal("real tool context lost registry")
		}
	default:
		t.Fatal("tool was not invoked")
	}
}

type selectionConfig struct{ provider, id string }

func (c selectionConfig) ProviderID() string { return c.provider }

type selectionClient struct {
	provider string
	calls    *[]string
}

func (c selectionClient) ProviderID() string { return c.provider }
func (c selectionClient) SelectModel(config model.Config) (model.Model, error) {
	cfg, ok := config.(selectionConfig)
	if !ok || cfg.provider != c.provider {
		return nil, fmt.Errorf("wrong provider configuration")
	}
	m := testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) {
		*c.calls = append(*c.calls, c.provider+"/"+cfg.id)
		return testkit.Completion("done"), nil
	})
	return &m, nil
}

func TestModelSelectionSetups(t *testing.T) {
	for _, setup := range []string{"fixed", "one provider", "multiple providers", "turn override"} {
		t.Run(setup, func(t *testing.T) {
			var calls []string
			first := selectionClient{"first", &calls}
			initial, err := first.SelectModel(selectionConfig{"first", "initial"})
			if err != nil {
				t.Fatal(err)
			}
			next, err := first.SelectModel(selectionConfig{"first", "next"})
			if err != nil {
				t.Fatal(err)
			}
			recipe := sdk.Agent{Parameters: agentctx.AgentParameters{Model: initial}}
			expected := []string{"first/initial", "first/next"}
			if setup == "multiple providers" {
				clients, err := model.NewClientSet(map[string]model.Client{"first": first, "second": selectionClient{"second", &calls}})
				if err != nil {
					t.Fatal(err)
				}
				initial, err = clients.SelectModel("first", selectionConfig{"first", "initial"})
				if err != nil {
					t.Fatal(err)
				}
				next, err = clients.SelectModel("second", selectionConfig{"second", "next"})
				if err != nil {
					t.Fatal(err)
				}
				recipe.Clients = clients
				recipe.Parameters.Model = initial
				expected[1] = "second/next"
				if !clients.Owns(initial) || !clients.Owns(next) || model.IdentityOf(next).Client != "second" {
					t.Fatal("lost registry provenance")
				}
			}
			if setup == "fixed" {
				expected[1] = expected[0]
			}
			if setup == "turn override" {
				turns := 0
				recipe.Callbacks.Configure = func(sdk.ConfigurationContext) (sdk.AgentUpdate, error) {
					turns++
					if turns == 1 {
						return sdk.AgentUpdate{Parameters: sdk.AgentParametersUpdate{Model: &next}}, nil
					}
					return sdk.AgentUpdate{}, nil
				}
				expected = []string{"first/next", "first/initial"}
			}
			session := testkit.MustSession(t, recipe)
			for i := 0; i < 2; i++ {
				if i == 1 && (setup == "one provider" || setup == "multiple providers") {
					op, err := session.Update(t.Context(), sdk.AgentUpdate{Parameters: sdk.AgentParametersUpdate{Model: &next}})
					if err != nil {
						t.Fatal(err)
					}
					if err := op.Wait(t.Context()); err != nil {
						t.Fatal(err)
					}
				}
				if err := session.Start("hello"); err != nil {
					t.Fatal(err)
				}
				if _, err := session.Wait(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			if !reflect.DeepEqual(calls, expected) {
				t.Fatalf("model calls %v, want %v", calls, expected)
			}
			if setup == "turn override" && session.Parameters().Model != initial {
				t.Fatal("turn override changed baseline")
			}
		})
	}
}

func TestExecutionPolicyCanBeReplacedFromSnapshot(t *testing.T) {
	configured, err := tool.WithExecution(tooltest.Fixture{Spec: testkit.Spec("test")}, tool.ExecutionOptions{Mode: tool.ModelChoice})
	if err != nil {
		t.Fatal(err)
	}
	session := testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(nil)}, Tools: []tool.Tool{configured}})
	snapshot := session.Definition().Tools[0]
	foreground, err := tool.WithExecution(snapshot, tool.ExecutionOptions{Mode: tool.ForegroundOnly})
	if err != nil {
		t.Fatal(err)
	}
	registry, err := tool.NewRegistry([]tool.Tool{foreground})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := registry.Definitions()[0].Parameters["properties"].(map[string]any)["background"]; ok {
		t.Fatal("scheduling field retained after policy replacement")
	}
	if _, err := registry.PrepareCall(model.NewToolCall(model.ToolCallInput{Name: "test", Arguments: json.RawMessage(`{}`)})); err != nil {
		t.Fatal(err)
	}
	if _, err := tool.WithExecution(snapshot, tool.ExecutionOptions{Mode: tool.ModelChoice}); err != nil {
		t.Fatal(err)
	}
}

// windowModel reports a context window that its fixed input count nearly
// fills, and tells ordinary requests apart from compaction summaries.
type windowModel struct {
	window, count              int64
	primaryCalls, summaryCalls int
}

func (m *windowModel) ModelID() string                                   { return "window-model" }
func (m *windowModel) InputContextWindow(context.Context) (int64, error) { return m.window, nil }
func (m *windowModel) CountInputTokens(context.Context, model.Request) (model.TokenCount, error) {
	return model.TokenCount{Known: true, Tokens: m.count}, nil
}
func (m *windowModel) Generate(_ context.Context, r model.Request) (model.Response, error) {
	if strings.Contains(r.SystemPrompt(), "structured conversation checkpoint") {
		m.summaryCalls++
	} else {
		m.primaryCalls++
	}
	return testkit.Completion("done"), nil
}

// The SDK installs no compaction of its own: a session whose input nearly
// fills the model's window sends it as is.
func TestSessionInstallsNoCompactionByDefault(t *testing.T) {
	m := &windowModel{window: 10000, count: 9000}
	s := testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}})
	if s.Definition().Callbacks.ManageContext != nil {
		t.Fatal("SDK enabled compaction")
	}
	if err := s.Start(strings.Repeat("x", 40000)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Wait(t.Context()); err != nil || m.summaryCalls != 0 || m.primaryCalls != 1 {
		t.Fatalf("SDK default: err=%v summaries=%d requests=%d", err, m.summaryCalls, m.primaryCalls)
	}
}
