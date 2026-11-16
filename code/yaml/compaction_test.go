package yaml_test

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	codeyaml "github.com/tfukaza/zenloop/code/yaml"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/model"
)

func TestLoadCompactionBindsOnlySummaryModel(t *testing.T) {
	dir := t.TempDir()
	calls := 0
	cfg := codeyaml.SessionConfig{WorkingDir: dir, ResolveModel: func(_ context.Context, d code.ModelDefinition) (model.Model, error) {
		calls++
		if d.ID != "summary" || d.MaxOutputTokens != 4096 {
			return nil, errors.New("wrong model")
		}
		return harnessModel(nil), nil
	}}
	callback, err := codeyaml.LoadCompaction(t.Context(), cfg)
	if err != nil || callback == nil || calls != 0 {
		t.Fatalf("missing: %v %d", err, calls)
	}
	writeHarnessFile(t, dir, ".agent/config.yaml", "model: {id: primary}\ntools: []\ncompaction:\n  enabled: true\n  input_window_tokens: 96000\n  model: {id: summary}\n  summary_input_window_tokens: 64000\n")
	callback, err = codeyaml.LoadCompaction(t.Context(), cfg)
	if err != nil || callback == nil || calls != 1 {
		t.Fatalf("loaded: %v %d", err, calls)
	}
	cfg.RootOverrides.Compaction.Enabled = new(false)
	callback, err = codeyaml.LoadCompaction(t.Context(), cfg)
	if err != nil || callback != nil || calls != 1 {
		t.Fatalf("disabled: %v %d", err, calls)
	}
}

func TestCompactionConfigStrictValidationAndInheritance(t *testing.T) {
	for _, section := range []string{"enabled: true, input_window_tokens: -1", "mystery: 1", "enabled: null", "enabled: true, input_window_tokens: 1000, target_tokens: 2000", "enabled: false, enabled: true"} {
		t.Run(section, func(t *testing.T) {
			dir := t.TempDir()
			writeHarnessFile(t, dir, ".agent/config.yaml", "compaction: {"+section+"}\n")
			if _, err := codeyaml.LoadCompaction(t.Context(), codeyaml.SessionConfig{WorkingDir: dir}); err == nil {
				t.Fatal("invalid configuration accepted")
			}
		})
	}
	dir := t.TempDir()
	writeHarnessFile(t, dir, ".agent/config.yaml", "model: {id: fake}\ntools: []\nsubagents: [child]\ncompaction: {enabled: true, input_window_tokens: 1000}\n")
	writeHarnessFile(t, dir, ".agent/subagent/child.md", "---\nname: child\ndescription: child\nsubagents: []\ncompaction: {enabled: false}\n---\nChild prompt\n")
	cfg := codeyaml.SessionConfig{WorkingDir: dir, Model: harnessModel(nil), ResolveModel: func(context.Context, code.ModelDefinition) (model.Model, error) { return harnessModel(nil), nil }}
	loaded, err := codeyaml.LoadSession(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Root.Callbacks.ManageContext == nil || loaded.Root.Subagents[0].Callbacks.ManageContext != nil {
		t.Fatal("incorrect inheritance")
	}
}

func TestCompactionReloadAndHostOverride(t *testing.T) {
	dir := t.TempDir()
	writeHarnessFile(t, dir, ".agent/config.yaml", "tools: []\ncompaction: {enabled: true, input_window_tokens: 10000}\n")
	calls := 0
	cfg := codeyaml.SessionConfig{WorkingDir: dir, Model: harnessModel(func(context.Context, model.Request) (model.Response, error) {
		return model.Response{StopReason: model.Complete, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"})}, nil
	}), ManageContext: func(sdk.ContextManagementContext) error { calls++; return nil }, CompactionLogger: slog.New(slog.DiscardHandler)}
	loaded, err := codeyaml.LoadSession(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	loaded.Root.Callbacks.SystemPrompt = func(sdk.PromptContext) (string, error) { return "custom retained", nil }
	s, err := sdk.NewSession(t.Context(), loaded.Root, loaded.Config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	op, err := codeyaml.ReloadSession(t.Context(), s, cfg)
	if err != nil {
		t.Fatal(err)
	}
	task, err := op.Wait(t.Context())
	if err == nil && task == nil {
		err = s.Start("Continue with the updated configuration.")
	}
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || s.Definition().Callbacks.SystemPrompt == nil {
		t.Fatalf("override lost: calls=%d", calls)
	}
	writeHarnessFile(t, dir, ".agent/config.yaml", "tools: []\ncompaction: {enabled: false}\n")
	cfg.ManageContext = nil
	op, err = codeyaml.ReloadSession(t.Context(), s, cfg)
	if err != nil {
		t.Fatal(err)
	}
	task, err = op.Wait(t.Context())
	if err == nil && task == nil {
		err = s.Start("Continue with the updated configuration.")
	}
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if s.Definition().Callbacks.ManageContext != nil || calls != 1 {
		t.Fatal("reload did not disable compaction")
	}
	writeHarnessFile(t, dir, ".agent/config.yaml", "compaction: {enabled: true, input_window_tokens: 1}\n")
	if _, err := codeyaml.ReloadSession(t.Context(), s, cfg); err == nil || !strings.Contains(err.Error(), "compaction") {
		t.Fatalf("invalid reload: %v", err)
	}
}
