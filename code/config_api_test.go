package code_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/code"
	agentrecipe "github.com/tfukaza/zenloop/code/recipe"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/capability"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/skill"
)

type apiModel struct {
	calls   int
	request model.Request
}

func (*apiModel) ModelID() string { return "fake" }
func (m *apiModel) Generate(_ context.Context, r model.Request) (model.Response, error) {
	m.calls++
	m.request = r
	return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"}), StopReason: model.Complete}, nil
}

func TestCodingPromptIncludesWorkingDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "code & workspace")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	m := &apiModel{}
	config := code.Config{Root: agentrecipe.AgentConfigUpdate{Compaction: agentrecipe.CompactionOverrides{Enabled: new(false)}}}
	setup, err := code.BindSession(t.Context(), config, code.Bindings{WorkingDir: dir, Model: m})
	if err != nil {
		t.Fatal(err)
	}
	session, err := sdk.NewSession(t.Context(), setup.Root, setup.Config)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close(context.Background())
	if err := session.Start("Inspect the project"); err != nil {
		t.Fatal(err)
	}
	if _, err := session.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	escapedDir := strings.ReplaceAll(dir, "&", "&amp;")
	if !strings.Contains(m.request.SystemPrompt(), escapedDir) {
		t.Fatalf("escaped working directory missing from system prompt: %q", m.request.SystemPrompt())
	}
}

func TestTypedConfigurationIgnoresFilesAndUpdatesWithoutInference(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".zenloop"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".zenloop/config.yaml"), []byte("invalid: ["), 0600); err != nil {
		t.Fatal(err)
	}
	m := &apiModel{}
	setup, err := code.BindSession(t.Context(), code.Config{Root: agentrecipe.AgentConfigUpdate{Compaction: agentrecipe.CompactionOverrides{Enabled: new(false)}}}, code.Bindings{WorkingDir: dir, Model: m})
	if err != nil {
		t.Fatal(err)
	}
	if setup.Root.Callbacks.AfterTask != nil || setup.Root.Callbacks.AfterTool != nil {
		t.Fatal("harness installed progress callbacks by default")
	}
	s, err := sdk.NewSession(t.Context(), setup.Root, setup.Config)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(context.Background())
	if m.calls != 0 {
		t.Fatal("startup invoked model")
	}
	sections := []string{"skills", "agents"}
	sectionUpdate, err := code.ApplyAgentConfig(t.Context(), s, agentrecipe.AgentConfigUpdate{SystemPromptSections: &sections}, code.Bindings{})
	if err != nil {
		t.Fatal(err)
	}
	if task, err := sectionUpdate.Wait(t.Context()); err != nil || task != nil || m.calls != 0 {
		t.Fatalf("section update started inference: task=%v err=%v calls=%d", task, err, m.calls)
	}
	sections[0] = "identity"
	if got := s.Parameters().SystemPromptSections; !slices.Contains(got, "skills") || !slices.Contains(got, "agents") || len(got) != 2 {
		t.Fatalf("section update not applied as an owned list: %v", got)
	}
	for _, enabled := range []bool{false, true} {
		op, err := code.ApplyAgentConfig(t.Context(), s, agentrecipe.AgentConfigUpdate{Capabilities: capability.Update{Tools: map[string]bool{"bash": enabled}}}, code.Bindings{})
		if err != nil {
			t.Fatal(err)
		}
		task, err := op.Wait(t.Context())
		if err != nil || task != nil || m.calls != 0 {
			t.Fatalf("update task=%v err=%v calls=%d", task, err, m.calls)
		}
		if s.Capabilities().Tools["bash"] != enabled {
			t.Fatal("selection not applied")
		}
	}
	before := s.Name()
	op, err := code.ApplyAgentConfig(t.Context(), s, agentrecipe.AgentConfigUpdate{Name: new("must-not-apply"), Capabilities: capability.Update{Tools: map[string]bool{"unknown": true}}}, code.Bindings{})
	if err == nil {
		_, err = op.Wait(t.Context())
	}
	if err == nil || s.Name() != before {
		t.Fatal("invalid patch partially applied")
	}
	err = s.Start("Inspect the project")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range m.request.Tools().All() {
		names = append(names, tool.Name())
	}
	if !reflect.DeepEqual(names, []string{"bash", "edit", "glob", "read", "search", "write"}) {
		t.Fatalf("default effective tools %v", names)
	}
}
func TestTypedModelReplacementIsComplete(t *testing.T) {
	m := &apiModel{}
	initialOptions := struct{ Tag string }{Tag: "initial-only"}
	setup, err := code.BindSession(t.Context(), code.Config{Root: agentrecipe.AgentConfigUpdate{Model: agentrecipe.ModelOverrides{Client: new("initial"), ID: new("initial-model"), Options: initialOptions}, Compaction: agentrecipe.CompactionOverrides{Enabled: new(false)}}}, code.Bindings{WorkingDir: t.TempDir(), ResolveModel: func(_ context.Context, d code.ModelDefinition) (model.Model, error) {
		if !reflect.DeepEqual(d.Options, initialOptions) {
			t.Fatalf("initial options lost: %+v", d)
		}
		return m, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	s, err := sdk.NewSession(t.Context(), setup.Root, setup.Config)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(context.Background())
	called := 0
	bindings := code.Bindings{ResolveModel: func(_ context.Context, d code.ModelDefinition) (model.Model, error) {
		called++
		if d.Client != "next" || d.ID != "replacement" || d.Options != nil {
			t.Fatalf("replacement leaked settings: %+v", d)
		}
		return m, nil
	}}
	if _, err := code.ApplyAgentConfig(t.Context(), s, agentrecipe.AgentConfigUpdate{Model: agentrecipe.ModelOverrides{ID: new("incomplete")}}, bindings); err == nil || called != 0 {
		t.Fatal("incomplete model reached resolver")
	}
	op, err := code.ApplyAgentConfig(t.Context(), s, agentrecipe.AgentConfigUpdate{Model: agentrecipe.ModelOverrides{Client: new("next"), ID: new("replacement")}}, bindings)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = op.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if called != 1 || m.calls != 0 {
		t.Fatal("model binding performed inference")
	}
}

func TestRuntimeExecutionPreservesSelectionsAndCompactionReplacementIsExplicit(t *testing.T) {
	m := &apiModel{}
	setup, err := code.BindSession(t.Context(), code.Config{Root: agentrecipe.AgentConfigUpdate{Compaction: agentrecipe.CompactionOverrides{Enabled: new(false)}, Capabilities: capability.Update{Tools: map[string]bool{"bash": false}}}}, code.Bindings{WorkingDir: t.TempDir(), Model: m})
	if err != nil {
		t.Fatal(err)
	}
	setup.Root.Callbacks.ManageContext = func(sdk.ContextManagementContext) error { return nil }
	s, err := sdk.NewSession(t.Context(), setup.Root, setup.Config)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(context.Background())
	op, err := code.ApplyAgentConfig(t.Context(), s, agentrecipe.AgentConfigUpdate{Execution: map[string]agentrecipe.ExecutionOverrides{"bash": {Mode: new("foreground-only")}}}, code.Bindings{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = op.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if s.Capabilities().Tools["bash"] || m.calls != 0 {
		t.Fatal("execution edit re-enabled tool or performed inference")
	}
	if _, err := code.ApplyAgentConfig(t.Context(), s, agentrecipe.AgentConfigUpdate{Compaction: agentrecipe.CompactionOverrides{Enabled: new(false)}}, code.Bindings{}); err == nil {
		t.Fatal("implicit partial runtime compaction accepted")
	}
	op, err = code.ApplyAgentConfig(t.Context(), s, agentrecipe.AgentConfigUpdate{ReplaceCompaction: &agentrecipe.CompactionOverrides{Enabled: new(false)}}, code.Bindings{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = op.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if s.Definition().Callbacks.ManageContext != nil || m.calls != 0 {
		t.Fatal("replacement did not disable compaction silently")
	}
}

func TestBindingCancellationReturnsNoUsableSetup(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	setup, err := code.BindSession(ctx, code.Config{Root: agentrecipe.AgentConfigUpdate{Model: agentrecipe.ModelOverrides{Client: new("openai"), ID: new("test")}, Compaction: agentrecipe.CompactionOverrides{Enabled: new(false)}}}, code.Bindings{WorkingDir: t.TempDir(), ResolveModel: func(context.Context, code.ModelDefinition) (model.Model, error) { cancel(); return &apiModel{}, nil }})
	if !errors.Is(err, context.Canceled) || setup.Root != nil || setup.Config.WorkingDir != "" {
		t.Fatalf("setup=%+v err=%v", setup, err)
	}
}

func TestCodeSkillSelectionsRequireAssignmentsAndRespectPolicy(t *testing.T) {
	skillDefinitions := []skill.Definition{
		{Name: "assigned", Description: "Assigned", Instructions: "Assigned"},
		{Name: "other", Description: "Other", Instructions: "Other"},
	}
	for _, tc := range []struct {
		name      string
		skills    []string
		overrides map[string]bool
		denied    []string
		want      bool
		wantError bool
	}{
		{name: "explicit default", skills: []string{"assigned"}, want: true},
		{name: "cleared"},
		{name: "override denies", skills: []string{"assigned"}, overrides: map[string]bool{"assigned": false}},
		{name: "session denies", skills: []string{"assigned"}, denied: []string{"assigned"}},
		{name: "override outside list", skills: []string{"assigned"}, overrides: map[string]bool{"other": true}, wantError: true},
		{name: "override exceeds session policy", skills: []string{"assigned"}, overrides: map[string]bool{"assigned": true}, denied: []string{"assigned"}, wantError: true},
		{name: "unknown skill", skills: []string{"missing"}, wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setup, err := code.BindSession(t.Context(), code.Config{
				Skills:  skillDefinitions,
				Session: code.SessionSettings{Policy: capability.Policy{Skills: capability.Rules{Deny: tc.denied}}},
				Root: agentrecipe.AgentConfigUpdate{
					Skills:       &tc.skills,
					Capabilities: capability.Update{Skills: tc.overrides},
				},
			}, code.Bindings{Model: &apiModel{}})
			if tc.wantError {
				if err == nil {
					t.Fatal("invalid skill selection was bound")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			selections := setup.Root.Capabilities.Skills
			if len(setup.Root.Skills) != 2 || selections["assigned"] != tc.want || selections["other"] {
				t.Fatalf("unexpected skill registrations or selections: %+v", selections)
			}
		})
	}
}

func TestQueuedCodeSkillListClearsGrantsAddedByEarlierReload(t *testing.T) {
	m := &apiModel{}
	initial := []skill.Definition{{Name: "first", Description: "First", Instructions: "First"}}
	newSkill := skill.Definition{Name: "second", Description: "Second", Instructions: "Second"}
	started, release := make(chan struct{}), make(chan struct{})
	a := &sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}, Skills: initial}
	a.Callbacks.ReloadConfig = func(ctx context.Context, _ *sdk.Agent) (sdk.AgentUpdate, error) {
		close(started)
		select {
		case <-release:
		case <-ctx.Done():
			return sdk.AgentUpdate{}, ctx.Err()
		}
		definitions := []skill.Definition{initial[0], newSkill}
		return sdk.AgentUpdate{Skills: &definitions}, nil
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	s, err := sdk.NewSession(ctx, a, sdk.SessionConfig{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	reload, err := s.Reload(ctx)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	update, err := code.ApplyAgentConfig(ctx, s, agentrecipe.AgentConfigUpdate{Skills: new([]string)}, code.Bindings{})
	close(release)
	if err != nil {
		t.Fatal(err)
	}
	for _, operation := range []*sdk.OperationHandle{reload, update} {
		if _, err := operation.Wait(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if len(s.EffectiveDefinition().Skills) != 0 || len(s.Definition().Skills) != 2 {
		t.Fatalf("queued clear did not preserve registrations and clear selection: %+v", s.Capabilities().Skills)
	}
}

func TestSelectModelAcceptsCompiledProviderOptions(t *testing.T) {
	fixtures := map[string]string{
		"openai":     `{"reasoning":{"effort":"low"},"temperature":1}`,
		"anthropic":  `{"thinking":{"type":"disabled"},"temperature":0.5}`,
		"google":     `{"thinking_level":"low","seed":42}`,
		"openrouter": `{"reasoning":{"enabled":true},"provider":{"sort":"latency","allow_fallbacks":false},"temperature":0.75}`,
		"inception":  `{"reasoning_effort":"low","temperature":0.75}`,
	}
	bindings, err := code.ConfigureClients(code.Bindings{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range code.Providers() {
		t.Run(name, func(t *testing.T) {
			options, err := code.NewModelOptions(name)
			if err != nil {
				t.Fatal(err)
			}
			value := reflect.ValueOf(options)
			if value.Kind() != reflect.Pointer || value.IsNil() {
				t.Fatalf("options factory returned %T", options)
			}
			fixture, ok := fixtures[name]
			if !ok {
				t.Fatalf("missing provider fixture %s", name)
			}
			if err := json.Unmarshal([]byte(fixture), options); err != nil {
				t.Fatal(err)
			}
			for _, input := range []any{options, value.Elem().Interface(), nil} {
				client, err := code.SelectModel(t.Context(), code.ModelDefinition{Client: name, ID: "test-model", Options: input}, bindings.Clients)
				if err != nil {
					t.Fatalf("options %T: %v", input, err)
				}
				if client.ModelID() != "test-model" {
					t.Fatalf("model ID %q", client.ModelID())
				}
			}

			// A recognized type with invalid values proves options reach validation.
			invalid, _ := code.NewModelOptions(name)
			field := reflect.ValueOf(invalid).Elem().FieldByName("Temperature")
			if field.IsValid() {
				if err := json.Unmarshal([]byte(`{"temperature":-1}`), invalid); err != nil {
					t.Fatal(err)
				}
				if _, err := code.SelectModel(t.Context(), code.ModelDefinition{Client: name, ID: "test-model", Options: invalid}, bindings.Clients); err == nil {
					t.Fatal("provider options bypassed constructor validation")
				}
			}
			if _, err := code.SelectModel(t.Context(), code.ModelDefinition{Client: name, ID: "test-model", Options: struct{}{}}, bindings.Clients); err == nil {
				t.Fatal("wrong options type accepted")
			}
		})
	}
	if _, err := code.NewModelOptions("not-compiled"); err == nil {
		t.Fatal("unknown provider accepted")
	}
}
