package code_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/model"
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
func TestTypedConfigurationIgnoresFilesAndUpdatesWithoutInference(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".agent"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".agent/config.yaml"), []byte("invalid: ["), 0600); err != nil {
		t.Fatal(err)
	}
	m := &apiModel{}
	setup, err := code.BindSession(t.Context(), code.Config{Root: code.AgentConfigUpdate{Compaction: code.CompactionOverrides{Enabled: new(false)}}}, code.Bindings{WorkingDir: dir, Model: m})
	if err != nil {
		t.Fatal(err)
	}
	if setup.Root.Callbacks.OnEvent != nil || setup.Root.Callbacks.AfterTask != nil || setup.Root.Callbacks.AfterTool != nil {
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
	for _, enabled := range []bool{false, true} {
		op, err := code.ApplyAgentConfig(t.Context(), s, code.AgentConfigUpdate{Capabilities: sdk.CapabilityUpdate{Tools: map[string]bool{"bash": enabled}}}, code.Bindings{})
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
	op, err := code.ApplyAgentConfig(t.Context(), s, code.AgentConfigUpdate{Name: new("must-not-apply"), Capabilities: sdk.CapabilityUpdate{Tools: map[string]bool{"unknown": true}}}, code.Bindings{})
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
	setup, err := code.BindSession(t.Context(), code.Config{Root: code.AgentConfigUpdate{Model: code.ModelOverrides{Client: new("initial"), ID: new("initial-model"), Options: initialOptions}, Compaction: code.CompactionOverrides{Enabled: new(false)}}}, code.Bindings{WorkingDir: t.TempDir(), ResolveModel: func(_ context.Context, d code.ModelDefinition) (model.Model, error) {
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
	if _, err := code.ApplyAgentConfig(t.Context(), s, code.AgentConfigUpdate{Model: code.ModelOverrides{ID: new("incomplete")}}, bindings); err == nil || called != 0 {
		t.Fatal("incomplete model reached resolver")
	}
	op, err := code.ApplyAgentConfig(t.Context(), s, code.AgentConfigUpdate{Model: code.ModelOverrides{Client: new("next"), ID: new("replacement")}}, bindings)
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
	setup, err := code.BindSession(t.Context(), code.Config{Root: code.AgentConfigUpdate{Compaction: code.CompactionOverrides{Enabled: new(false)}, Capabilities: sdk.CapabilityUpdate{Tools: map[string]bool{"bash": false}}}}, code.Bindings{WorkingDir: t.TempDir(), Model: m})
	if err != nil {
		t.Fatal(err)
	}
	setup.Root.Callbacks.ManageContext = func(sdk.ContextManagementContext) error { return nil }
	s, err := sdk.NewSession(t.Context(), setup.Root, setup.Config)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(context.Background())
	op, err := code.ApplyAgentConfig(t.Context(), s, code.AgentConfigUpdate{Execution: map[string]code.ExecutionOverrides{"bash": {Mode: new("foreground-only")}}}, code.Bindings{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = op.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if s.Capabilities().Tools["bash"] || m.calls != 0 {
		t.Fatal("execution edit re-enabled tool or performed inference")
	}
	if _, err := code.ApplyAgentConfig(t.Context(), s, code.AgentConfigUpdate{Compaction: code.CompactionOverrides{Enabled: new(false)}}, code.Bindings{}); err == nil {
		t.Fatal("implicit partial runtime compaction accepted")
	}
	op, err = code.ApplyAgentConfig(t.Context(), s, code.AgentConfigUpdate{ReplaceCompaction: &code.CompactionOverrides{Enabled: new(false)}}, code.Bindings{})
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
	setup, err := code.BindSession(ctx, code.Config{Root: code.AgentConfigUpdate{Model: code.ModelOverrides{Client: new("openai"), ID: new("test")}, Compaction: code.CompactionOverrides{Enabled: new(false)}}}, code.Bindings{WorkingDir: t.TempDir(), ResolveModel: func(context.Context, code.ModelDefinition) (model.Model, error) { cancel(); return &apiModel{}, nil }})
	if !errors.Is(err, context.Canceled) || setup.Root != nil || setup.Config.WorkingDir != "" {
		t.Fatalf("setup=%+v err=%v", setup, err)
	}
}
