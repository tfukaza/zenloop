package yaml_test

import (
	"context"
	"encoding/json"
	agentrecipe "github.com/tfukaza/zenloop/sdk/recipe"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	codeyaml "github.com/tfukaza/zenloop/code/yaml"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
)

func TestHarnessYAMLSelectsCompiledModel(t *testing.T) {
	available := false
	for _, name := range code.Providers() {
		available = available || name == "anthropic"
	}
	if !available {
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
	loaded.Root.Callbacks.ReviewTaskResult = func(sdk.TaskEndContext) (sdk.TaskEndDecision, error) { endCalls++; return sdk.TaskEndDecision{}, nil }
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
	task, err := op.Wait(t.Context())
	if err == nil && task == nil {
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
	h, err := s.Update(t.Context(), sdk.AgentUpdate{Capabilities: sdk.CapabilityUpdate{Tools: map[string]bool{"bash": true}}})
	if err == nil {
		_, err = h.Wait(t.Context())
	}
	if err == nil {
		t.Fatal("denied builtin re-enabled")
	}
	replacements := s.Definition().Tools
	h, err = s.Update(t.Context(), sdk.AgentUpdate{Tools: &replacements, Capabilities: sdk.CapabilityUpdate{Tools: map[string]bool{"bash": true}}})
	if err == nil {
		_, err = h.Wait(t.Context())
	}
	if err == nil {
		t.Fatal("replacement tool catalog bypassed denied builtin")
	}
	if s.Capabilities().Tools["bash"] || s.Parameters().SystemPrompt != "NEW" {
		t.Fatal("rejected enable changed configuration")
	}
}
