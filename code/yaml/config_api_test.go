package yaml_test

import (
	"context"
	agentrecipe "github.com/tfukaza/zenloop/sdk/recipe"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/code"
	codeyaml "github.com/tfukaza/zenloop/code/yaml"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/model"
)

func TestYAMLAndGoConfigurationEquivalent(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".zenloop"), 0700); err != nil {
		t.Fatal(err)
	}
	text := `session:
  work_limits: {max_background_tools: 2, max_subagent_tasks: 3}
  policy:
    tools: {deny: [bash]}
defaults:
  tools: [read]
  compaction: {enabled: false}
root:
  name: researcher
  system_prompt: Inspect carefully.
`
	if err := os.WriteFile(filepath.Join(dir, ".zenloop/config.yaml"), []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	parsed, err := codeyaml.Load(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	direct := code.Config{Session: code.SessionSettings{WorkLimits: sdk.WorkLimits{MaxBackgroundTools: 2, MaxSubagentTasks: 3}, Policy: sdk.CapabilityPolicy{Tools: sdk.NameRules{Deny: []string{"bash"}}}}, Defaults: agentrecipe.AgentConfigUpdate{Tools: new([]string{"read"}), Compaction: agentrecipe.CompactionOverrides{Enabled: new(false)}}, Root: agentrecipe.AgentConfigUpdate{Name: new("researcher"), SystemPrompt: new("Inspect carefully.")}}
	var requests []model.Request
	m := harnessModel(func(_ context.Context, r model.Request) (model.Response, error) {
		requests = append(requests, r)
		return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"}), StopReason: model.Complete}, nil
	})
	for _, document := range []code.Config{parsed, direct} {
		setup, err := code.BindSession(t.Context(), document, code.Bindings{WorkingDir: dir, Model: m})
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(setup.Config.WorkLimits, direct.Session.WorkLimits) {
			t.Fatal("session limits lost")
		}
		s, err := sdk.NewSession(t.Context(), setup.Root, setup.Config)
		if err != nil {
			t.Fatal(err)
		}
		err = s.Start("Review")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = s.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
		s.Close(context.Background())
	}
	if len(requests) != 2 || strings.Split(requests[0].SystemPrompt(), "<agent-identity>")[0] != strings.Split(requests[1].SystemPrompt(), "<agent-identity>")[0] {
		t.Fatal("Go/YAML prompt mismatch")
	}
	for _, r := range requests {
		if r.Tools().Len() != 1 || r.Tools().At(0).Name() != "read" {
			t.Fatal("Go/YAML capabilities mismatch")
		}
	}
	if err := os.WriteFile(filepath.Join(dir, ".zenloop/config.yaml"), []byte("tools: [read]\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := codeyaml.Load(t.Context(), dir); err == nil {
		t.Fatal("retired flat root accepted")
	}
}

func TestStandaloneCompactionUsesRootOverrides(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".zenloop"), 0700); err != nil {
		t.Fatal(err)
	}
	text := "defaults:\n  compaction: {enabled: true, input_window_tokens: 10000}\nroot:\n  compaction: {enabled: false}\n"
	if err := os.WriteFile(filepath.Join(dir, ".zenloop/config.yaml"), []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	callback, err := codeyaml.LoadCompaction(t.Context(), codeyaml.SessionConfig{WorkingDir: dir})
	if err != nil || callback != nil {
		t.Fatalf("root compaction disable ignored: %v", err)
	}
	if !slices.Contains(code.Providers(), "openai") {
		return
	}
	text = "defaults:\n  model: {client: openai}\nroot:\n  compaction:\n    input_window_tokens: 10000\n    summary_input_window_tokens: 10000\n    model:\n      client: openai\n      id: summary\n      options: {temperature: 0.25}\n"
	if err := os.WriteFile(filepath.Join(dir, ".zenloop/config.yaml"), []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	calls := 0
	callback, err = codeyaml.LoadCompaction(t.Context(), codeyaml.SessionConfig{WorkingDir: dir, ResolveModel: func(_ context.Context, selection code.ModelDefinition) (model.Model, error) {
		calls++
		want, err := code.NewModelOptions("openai")
		if err != nil {
			t.Fatal(err)
		}
		if reflect.TypeOf(selection.Options) != reflect.TypeOf(want) {
			t.Fatalf("summary options were not provider-typed: %T", selection.Options)
		}
		value := reflect.ValueOf(selection.Options).Elem().FieldByName("Temperature")
		if value.IsNil() || value.Elem().Float() != 0.25 {
			t.Fatal("summary options lost")
		}
		return harnessModel(nil), nil
	}})
	if err != nil || callback == nil || calls != 1 {
		t.Fatalf("root summary binding: callback=%v calls=%d error=%v", callback != nil, calls, err)
	}
}
