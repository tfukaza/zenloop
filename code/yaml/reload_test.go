package yaml_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tfukaza/zenloop/code"
	agentrecipe "github.com/tfukaza/zenloop/code/recipe"
	codeyaml "github.com/tfukaza/zenloop/code/yaml"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/capability"
	"github.com/tfukaza/zenloop/sdk/model"
)

func TestHarnessYAMLSelectsCompiledModel(t *testing.T) {
	if !slices.Contains(code.Providers(), "anthropic") {
		t.Skip("Anthropic adapter excluded by build tags")
	}

	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Path != "/v1/messages" || r.Header.Get("Authorization") != "Bearer local-test-key" {
			t.Errorf("request: %s %s", r.Method, r.URL.Path)
		}
		var body struct {
			Model     string `json:"model"`
			MaxTokens int    `json:"max_tokens"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if body.Model != "yaml-model" || body.MaxTokens != 27 {
			t.Errorf("selection: %+v", body)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"model":"yaml-model","stop_reason":"end_turn","content":[{"type":"text","text":"done"}]}`))
	}))
	defer server.Close()
	dir := t.TempDir()
	writeHarnessFile(t, dir, ".zenloop/config.yaml", "clients: {anthropic: {provider: anthropic, base_url: "+server.URL+", connection: {credential: {source: env, variable: HARNESS_ANTHROPIC_KEY}}}}\nmodel: {client: anthropic, id: yaml-model, max_output_tokens: 27, input_context_window_tokens: 10000}\ntools: []\n")
	t.Setenv("HARNESS_ANTHROPIC_KEY", "local-test-key")
	session, err := codeyaml.NewSession(t.Context(), codeyaml.SessionConfig{WorkingDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close(context.Background()) })
	if requests.Load() != 0 {
		t.Fatal("construction performed inference")
	}
	err = session.Start("hello")
	if err != nil {
		t.Fatal(err)
	}
	result, err := session.Wait(t.Context())
	if err != nil || result.Text != "done" || requests.Load() != 1 {
		t.Fatalf("run: %+v %v requests=%d", result, err, requests.Load())
	}
}

func TestHarnessUpfrontModelAndReload(t *testing.T) {
	dir := t.TempDir()
	writeHarnessFile(t, dir, ".zenloop/config.yaml", "name: initial\nsystem_prompt: Initial\ntools: [read]\n")
	var prompts []string
	client := harnessModel(func(_ context.Context, request model.Request) (model.Response, error) {
		if request.Tools().Len() != 1 || request.Tools().At(0).Name() != "spawn_agent" {
			t.Errorf("cleared tools still advertised: %+v", request.Tools())
		}
		prompts = append(prompts, request.SystemPrompt())
		return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"}), StopReason: model.Complete}, nil
	})
	helper := &sdk.Agent{Name: "compiled", Description: "Compiled helper", Parameters: agentctx.AgentParameters{Model: client}}
	config := codeyaml.SessionConfig{WorkingDir: dir, Model: client, Subagents: []*sdk.Agent{helper}, RootOverrides: agentrecipe.AgentConfigUpdate{Limits: agentrecipe.LimitsOverrides{MaxConcurrentTools: new(7)}}}
	loaded, err := codeyaml.LoadSession(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	loaded.Root.Callbacks.SystemPrompt = func(sdk.PromptContext) (string, error) { return "GO CALLBACK", nil }
	endCalls := 0
	loaded.Root.Callbacks.ReviewTaskResult = func(sdk.TaskReviewContext) (sdk.TaskReviewDecision, error) {
		endCalls++
		return sdk.TaskReviewDecision{}, nil
	}
	session, err := sdk.NewSession(t.Context(), loaded.Root, loaded.Config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close(context.Background()) })
	writeHarnessFile(t, dir, ".zenloop/config.yaml", "name: reloaded\nsystem_prompt: Reloaded\ntools: []\nlimits: {max_concurrent_tools: 2}\n")
	op, err := reloadForTest(t.Context(), session)
	if err != nil {
		t.Fatal(err)
	}
	err = op.Wait(t.Context())
	if err == nil {
		err = session.Start("Continue with the updated configuration.")
	}
	if err != nil {
		t.Fatal(err)
	}
	if _, err = session.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if session.Name() != "reloaded" || session.Parameters().SystemPrompt != "Reloaded" || session.Parameters().MaxConcurrentTools != 7 {
		t.Fatalf("reload: %+v", session.Snapshot())
	}
	if got := session.Subagents(); len(got) != 1 || got[0].Name != "compiled" {
		t.Fatalf("Go helper lost: %+v", got)
	}
	err = session.Start("check callback")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := session.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(prompts) != 2 || !strings.Contains(prompts[0], "GO CALLBACK") || endCalls != 2 {
		t.Fatalf("callback lost: %v", prompts)
	}
	before := session.Snapshot()
	writeHarnessFile(t, dir, ".zenloop/config.yaml", "unknown: rejected\n")
	if _, err := reloadForTest(t.Context(), session); err == nil {
		t.Fatal("invalid reload accepted")
	}
	after := session.Snapshot()
	if before.Name != after.Name || before.Parameters.SystemPrompt != after.Parameters.SystemPrompt || !reflect.DeepEqual(before.Subagents, after.Subagents) {
		t.Fatalf("failed reload changed state: %+v", after)
	}
}

func TestHarnessRootModelDoesNotOverrideChildren(t *testing.T) {
	dir := t.TempDir()
	writeHarnessFile(t, dir, ".zenloop/config.yaml", "model: {id: child-model}\nsubagents: [child]\n")
	writeHarnessFile(t, dir, ".zenloop/agents/child.md", "---\nname: child\ndescription: Child\nsubagents: []\n---\n")
	recorder := &modelRecorder{}
	root := harnessModel(nil)
	loaded, err := codeyaml.LoadSession(t.Context(), codeyaml.SessionConfig{WorkingDir: dir, Model: root, ResolveModel: recorder.factory})
	if err != nil {
		t.Fatal(err)
	}
	if len(recorder.selections) != 1 || recorder.selections[0].ID != "child-model" || len(loaded.Root.Subagents) != 1 {
		t.Fatalf("root override leaked: %+v", recorder.selections)
	}
}

func TestFullReloadRetainsDeniedBuiltinCatalogWithoutEnablingIt(t *testing.T) {
	dir := t.TempDir()
	config := func(prompt string) string {
		return "session:\n  policy:\n    tools: {deny: [bash]}\ndefaults:\n  compaction: {enabled: false}\nroot:\n  system_prompt: " + prompt + "\n"
	}
	path := writeHarnessFile(t, dir, ".zenloop/config.yaml", "")
	if err := os.WriteFile(path, []byte(config("OLD")), 0600); err != nil {
		t.Fatal(err)
	}
	m := harnessModel(func(_ context.Context, r model.Request) (model.Response, error) {
		for _, definition := range r.Tools().All() {
			if definition.Name() == "bash" {
				t.Error("denied bash exposed to model")
			}
		}
		return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"}), StopReason: model.Complete}, nil
	})
	s, err := codeyaml.NewSession(t.Context(), codeyaml.SessionConfig{WorkingDir: dir, Model: m})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	if err := os.WriteFile(path, []byte(config("NEW")), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := reloadForTest(t.Context(), s); err != nil {
		t.Fatal(err)
	}
	if s.Parameters().SystemPrompt != "NEW" {
		t.Fatal("reload rejected disabled catalog tool")
	}
	registered := false
	for _, candidate := range s.Definition().Tools {
		registered = registered || candidate.Definition().Name == "bash"
	}
	if !registered {
		t.Fatal("denied registered tool was discarded")
	}
	if enabled, known := s.Capabilities().Tools["bash"]; !known || enabled {
		t.Fatalf("denied tool state: %+v", s.Capabilities().Tools)
	}
	h, err := s.Update(t.Context(), sdk.AgentUpdate{Capabilities: capability.Update{Tools: map[string]bool{"bash": true}}})
	if err == nil {
		err = h.Wait(t.Context())
	}
	if err == nil {
		t.Fatal("denied builtin re-enabled")
	}
	replacements := s.Definition().Tools
	h, err = s.Update(t.Context(), sdk.AgentUpdate{Tools: &replacements, Capabilities: capability.Update{Tools: map[string]bool{"bash": true}}})
	if err == nil {
		err = h.Wait(t.Context())
	}
	if err == nil {
		t.Fatal("replacement tool catalog bypassed denied builtin")
	}
	if s.Capabilities().Tools["bash"] || s.Parameters().SystemPrompt != "NEW" {
		t.Fatal("rejected enable changed configuration")
	}
}

func TestReloadTargetsInvokingFileAgentAndPreservesExistingSiblings(t *testing.T) {
	dir := t.TempDir()
	writeHarnessFile(t, dir, ".zenloop/config.yaml", "model: {id: test}\ncompaction: {enabled: false}\nsystem_prompt: ROOT OLD\ntools: []\nsubagents: [child]\n")
	childFile := ".zenloop/agents/child.md"
	writeChild := func(prompt string) {
		writeHarnessFile(t, dir, childFile, "---\nname: child\ndescription: Child\ntools: []\nsubagents: []\n---\n"+prompt)
	}
	writeChild("CHILD OLD")
	m := harnessModel(func(context.Context, model.Request) (model.Response, error) {
		return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"}), StopReason: model.Complete}, nil
	})
	root, err := codeyaml.NewSession(t.Context(), codeyaml.SessionConfig{WorkingDir: dir, Model: m, ResolveModel: func(context.Context, code.ModelDefinition) (model.Model, error) { return m, nil }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close(context.Background()) })
	children, err := root.PrepareChildren(sdk.SpawnRequest{Name: "child", Instruction: "task"}, sdk.SpawnRequest{Name: "child", Instruction: "task"})
	if err != nil {
		t.Fatal(err)
	}
	child, sibling := children[0], children[1]
	writeChild("CHILD NEW")
	if _, err := reloadForTest(t.Context(), child); err != nil {
		t.Fatal(err)
	}
	if err := root.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	if child.Parameters().SystemPrompt != "CHILD NEW" || sibling.Parameters().SystemPrompt != "CHILD OLD" || root.Parameters().SystemPrompt != "ROOT OLD" {
		t.Fatalf("reload escaped invoking agent: root=%q child=%q sibling=%q", root.Parameters().SystemPrompt, child.Parameters().SystemPrompt, sibling.Parameters().SystemPrompt)
	}
	writeHarnessFile(t, dir, childFile, "broken frontmatter")
	if _, err := reloadForTest(t.Context(), child); err == nil {
		t.Fatal("malformed source reload succeeded")
	}
	if child.Parameters().SystemPrompt != "CHILD NEW" {
		t.Fatal("failed reload changed child configuration")
	}
}

// reloadForTest waits for validation so rejection assertions observe application.
func reloadForTest(ctx context.Context, s *sdk.Session) (*sdk.OperationHandle, error) {
	h, err := s.Reload(ctx)
	if err != nil {
		return nil, err
	}
	err = h.Wait(ctx)
	return h, err
}

func TestSavedChildReloadUsesNamedDefinition(t *testing.T) {
	dir := t.TempDir()
	writeHarnessFile(t, dir, ".zenloop/config.yaml", "model: {id: child-model}\noutput_schema: {type: object, properties: {ok: {type: boolean}}}\nsubagents: [reviewer]\n")
	writeHarnessFile(t, dir, ".zenloop/agents/reviewer.yaml", "version: 1\nkind: Agent\nname: reviewer\nsystem_prompt: Original review\nsystem_prompt_sections: [identity]\n")
	cfg := codeyaml.SessionConfig{
		WorkingDir: dir, ResolveModel: func(_ context.Context, definition code.ModelDefinition) (model.Model, error) {
			return recipeTestModel(definition.ID), nil
		},
		RootOverrides: agentrecipe.AgentConfigUpdate{Model: agentrecipe.ModelOverrides{ID: new("root-model")}},
	}
	setup, _, _, err := codeyaml.OpenSession(t.Context(), cfg, codeyaml.OpenOptions{Persist: true})
	if err != nil {
		t.Fatal(err)
	}
	child := setup.Root.Subagents[0]
	if setup.Root.OutputSchema == nil || child.OutputSchema != nil {
		t.Fatal("fixture must give the root a schema and the child no schema")
	}
	writeHarnessFile(t, dir, ".zenloop/agents/reviewer.yaml", "version: 1\nkind: Agent\nname: reviewer\nsystem_prompt: Updated review\nsystem_prompt_sections: [skills]\n")
	patch, err := child.Callbacks.ReloadConfig(t.Context(), child)
	if err != nil {
		t.Fatal(err)
	}
	if patch.OutputSchema == nil || *patch.OutputSchema != nil || *patch.Parameters.SystemPrompt != "Updated review" || (*patch.Parameters.Model).ModelID() != "child-model" {
		t.Fatalf("child reload did not preserve its own binding: %+v", patch)
	}
	if patch.Parameters.SystemPromptSections == nil || !slices.Equal(*patch.Parameters.SystemPromptSections, []string{"skills"}) {
		t.Fatalf("child reload dropped section overrides: %+v", patch.Parameters)
	}
	bound, _, _, err := codeyaml.OpenSession(t.Context(), cfg, codeyaml.OpenOptions{Recipe: patch.CheckpointBinding})
	if err != nil {
		t.Fatal(err)
	}
	rebound, err := bound.Config.RestoreAgent(t.Context(), sdk.AgentCheckpoint{ParentID: "root", DefinitionPath: []string{child.Name}, Binding: patch.CheckpointBinding})
	if err != nil || rebound.OutputSchema != nil || rebound.Parameters.SystemPrompt != "Updated review" || rebound.Parameters.Model.ModelID() != "child-model" {
		t.Fatalf("rebound child: %+v, %v", rebound, err)
	}
	if !slices.Equal(rebound.Parameters.SystemPromptSections, []string{"skills"}) {
		t.Fatalf("rebound child dropped section overrides: %+v", rebound.Parameters)
	}
}

func TestSavedSkillResolvesFromSessionDirectory(t *testing.T) {
	dir := t.TempDir()
	writeHarnessFile(t, dir, ".zenloop/config.yaml", "model: {id: test}\nskills: [project-only]\n")
	path := writeHarnessFile(t, dir, ".agents/skills/project-only/SKILL.md", "---\nname: project-only\ndescription: Project fixture\n---\nReview changes.")
	writeHarnessFile(t, dir, ".agents/skills/unassigned/SKILL.md", "---\nname: unassigned\ndescription: Unassigned fixture\n---\nPrivate instructions")
	model := harnessModel(func(context.Context, model.Request) (model.Response, error) {
		t.Error("binding ran inference")
		return model.Response{}, nil
	})
	cfg := codeyaml.SessionConfig{WorkingDir: dir, Model: model}
	_, recipe, _, err := codeyaml.OpenSession(t.Context(), cfg, codeyaml.OpenOptions{Persist: true})
	if err != nil {
		t.Fatal(err)
	}
	writeHarnessFile(t, dir, ".zenloop/config.yaml", "invalid: [")
	setup, _, _, err := codeyaml.OpenSession(t.Context(), cfg, codeyaml.OpenOptions{Recipe: recipe})
	if err != nil {
		t.Fatal(err)
	}
	session, err := sdk.NewSession(t.Context(), setup.Root, setup.Config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close(context.Background()) })
	if skills := session.EffectiveDefinition().Skills; len(skills) != 1 || skills[0].Name != "project-only" {
		t.Fatalf("saved recipe enabled the wrong skills: %+v", skills)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := codeyaml.OpenSession(t.Context(), cfg, codeyaml.OpenOptions{Recipe: recipe}); err == nil || !strings.Contains(err.Error(), "saved skill") {
		t.Fatalf("missing saved skill: %v", err)
	}
}

type recipeTestModel string

func (m recipeTestModel) ModelID() string { return string(m) }
func (m recipeTestModel) Generate(context.Context, model.Request) (model.Response, error) {
	panic("binding must not run inference")
}

func TestRestoreAndInspectUseSavedDefinitionPath(t *testing.T) {
	dir := t.TempDir()
	writeHarnessFile(t, dir, ".zenloop/config.yaml", `model: {id: root-model}
limits: {max_model_calls: 9}
subagents: [worker]
`)
	writeHarnessFile(t, dir, ".zenloop/agents/worker.yaml", `version: 1
kind: Agent
name: worker
model: {id: child-model}
limits: {max_model_calls: 3}
`)
	cfg := codeyaml.SessionConfig{
		WorkingDir: dir,
		ResolveModel: func(_ context.Context, definition code.ModelDefinition) (model.Model, error) {
			return recipeTestModel(definition.ID), nil
		},
	}
	_, raw, _, err := codeyaml.OpenSession(t.Context(), cfg, codeyaml.OpenOptions{Persist: true})
	if err != nil {
		t.Fatal(err)
	}
	setup, _, _, err := codeyaml.OpenSession(t.Context(), cfg, codeyaml.OpenOptions{Recipe: raw})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		path  []string
		model string
		calls int
	}{
		{"root definition", []string{}, "root-model", 9},
		{"worker definition", []string{"worker"}, "child-model", 3},
		{"worker through shared catalog", []string{"worker", "worker"}, "child-model", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			saved := sdk.AgentCheckpoint{ID: "fork", ParentID: "parent", Name: "session name", DefinitionPath: tc.path, Binding: raw}
			rebound, err := setup.Config.RestoreAgent(t.Context(), saved)
			if err != nil || rebound.Parameters.Model.ModelID() != tc.model {
				t.Fatalf("rebound definition: %+v, %v", rebound, err)
			}
			inspected, err := codeyaml.InspectAgent("root", saved)
			if err != nil || inspected.MaxModelCalls != tc.calls {
				t.Fatalf("inspected definition: %+v, %v", inspected, err)
			}
		})
	}
	if _, err := codeyaml.InspectAgent("root", sdk.AgentCheckpoint{ID: "fork", ParentID: "root", Binding: raw}); err == nil {
		t.Fatal("inspection accepted a missing definition path")
	}
}
