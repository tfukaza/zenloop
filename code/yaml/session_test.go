package yaml_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	agentrecipe "github.com/tfukaza/zenloop/sdk/recipe"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/code/internal/testfixture"
	codeyaml "github.com/tfukaza/zenloop/code/yaml"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
)

func writeHarnessFile(t *testing.T, root, relative, text string) string {
	t.Helper()
	if relative == ".zenloop/config.yaml" {
		text = testfixture.RootYAML(text)
	}
	path := filepath.Join(root, relative)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}
func valuePointer[T any](v T) *T { return &v }

type harnessModel func(context.Context, model.Request) (model.Response, error)

func (harnessModel) ModelID() string           { return "test" }
func (harnessModel) InputContextWindow() int64 { return 128000 }

func (f harnessModel) Generate(ctx context.Context, r model.Request) (model.Response, error) {
	return f(ctx, r)
}

type modelRecorder struct {
	selections []code.ModelDefinition
	generated  atomic.Int32
	limit      int
}

func (r *modelRecorder) factory(_ context.Context, selection code.ModelDefinition) (model.Model, error) {
	if r.limit > 0 && len(r.selections) >= r.limit {
		return nil, fmt.Errorf("model factory exceeded %d selected definitions", r.limit)
	}
	r.selections = append(r.selections, selection)
	return harnessModel(func(context.Context, model.Request) (model.Response, error) {
		r.generated.Add(1)
		return model.Response{}, errors.New("loading must not invoke inference")
	}), nil
}
func toolNames(def *sdk.Agent) []string {
	var names []string
	for _, tool := range def.Tools {
		names = append(names, tool.Definition().Name)
	}
	return names
}
func rootModelOverride(id string) agentrecipe.AgentConfigUpdate {
	return agentrecipe.AgentConfigUpdate{Model: agentrecipe.ModelOverrides{ID: valuePointer(id)}}
}

func TestLoadSessionFallbackAndDiscoveryScope(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "workspace")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	writeHarnessFile(t, parent, ".zenloop/config.yaml", "invalid ancestor config")
	home := t.TempDir()
	writeHarnessFile(t, home, ".zenloop/config.yaml", "invalid home config")
	writeHarnessFile(t, home, ".pi/agent/SYSTEM.md", "HOME GUIDANCE")
	t.Setenv("HOME", home)
	writeHarnessFile(t, dir, ".zenloop/agents/nested/ignored.md", "invalid nested file")
	writeHarnessFile(t, dir, ".zenloop/agents/ignored.txt", "invalid other extension")
	writeHarnessFile(t, dir, ".agents/skills/unselected/SKILL.md", "---\nname: unselected\ndescription: Not selected\n---\nPRIVATE")
	recorder := &modelRecorder{}
	cfg, err := loadEffectiveSession(t, t.Context(), codeyaml.SessionConfig{WorkingDir: dir, RootOverrides: rootModelOverride("root-model"), ResolveModel: recorder.factory})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Config.WorkingDir != dir || !reflect.DeepEqual(toolNames(cfg.Root), []string{"bash", "edit", "glob", "read", "search", "write"}) || len(cfg.Root.Skills) != 0 || len(cfg.Root.Subagents) != 0 {
		t.Fatalf("fallback: %+v, tools %v", cfg, toolNames(cfg.Root))
	}
	if cfg.Root.Parameters.DeleteOnTaskEnd {
		t.Fatal("agents must be retained by default")
	}
	if cfg.Root.Parameters.MaxModelCalls != 32 || cfg.Root.Parameters.MaxConcurrentTools != 4 || cfg.Root.Parameters.ModelTimeout != 120*time.Second || cfg.Root.Parameters.ToolTimeout != 60*time.Second {
		t.Fatalf("defaults: %+v", cfg.Root.Parameters)
	}
	if len(recorder.selections) != 1 || recorder.selections[0].ID != "root-model" || recorder.selections[0].MaxOutputTokens != 4096 || recorder.generated.Load() != 0 {
		t.Fatalf("unexpected model binding: %+v", recorder.selections)
	}
	session, err := codeyaml.NewSession(t.Context(), codeyaml.SessionConfig{WorkingDir: dir, RootOverrides: rootModelOverride("root-model"), ResolveModel: recorder.factory})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close(context.Background()) })
	if len(session.Agents()) != 1 || len(session.Tasks()) != 0 || recorder.generated.Load() != 0 {
		t.Fatal("harness construction created runtime work")
	}
}

func TestLoadSessionBaselineAndFileGraph(t *testing.T) {
	dir := t.TempDir()
	writeHarnessFile(t, dir, ".zenloop/config.yaml", `name: coder
model: {client: baseline-provider, id: baseline-model, max_output_tokens: 99}
system_prompt: Baseline guidance
tools: [read]
skills: [selected]
subagents: [reviewer, tester]
limits: {max_model_calls: 8, model_timeout: 3s}
`)
	writeHarnessFile(t, dir, ".agents/skills/selected/SKILL.md", "---\nname: selected\ndescription: Selected skill\n---\nPRIVATE")
	writeHarnessFile(t, dir, ".zenloop/agents/review.md", `---
name: reviewer
description: Reviews code
model: {id: review-model}
tools: []
skills: []
subagents: [reviewer, tester]
limits: {max_model_calls: 5}
---
Review guidance.
`)
	writeHarnessFile(t, dir, ".zenloop/agents/test.md", "---\nname: tester\ndescription: Tasks tests\nsubagents: []\n---\n\n")
	writeHarnessFile(t, dir, ".zenloop/agents/unused.md", "---\nname: unused\ndescription: Not selected\nmodel: {client: unavailable, id: unused}\nsubagents: []\n---\nUnused guidance")
	tools := []string{"bash"}
	recorder := &modelRecorder{limit: 4}
	cfg, err := loadEffectiveSession(t, t.Context(), codeyaml.SessionConfig{WorkingDir: dir, ResolveModel: recorder.factory, RootOverrides: agentrecipe.AgentConfigUpdate{
		Model:        agentrecipe.ModelOverrides{Client: valuePointer("root-provider"), ID: valuePointer("root-model"), MaxOutputTokens: valuePointer(4096)},
		SystemPrompt: valuePointer(""), Tools: &tools, Limits: agentrecipe.LimitsOverrides{ToolTimeout: valuePointer(7 * time.Second)},
	}})
	if err != nil {
		t.Fatal(err)
	}
	wantSelections := []code.ModelDefinition{
		{Client: "root-provider", ID: "root-model", MaxOutputTokens: 4096},
		{Client: "baseline-provider", ID: "review-model", MaxOutputTokens: 99},
		{Client: "baseline-provider", ID: "baseline-model", MaxOutputTokens: 99},
		{Client: "unavailable", ID: "unused", MaxOutputTokens: 99},
	}
	if !reflect.DeepEqual(recorder.selections, wantSelections) || recorder.generated.Load() != 0 {
		t.Fatalf("factory selections: %+v; want %+v", recorder.selections, wantSelections)
	}
	root := cfg.Root
	if len(root.Subagents) != 2 {
		t.Fatalf("children: %+v", root.Subagents)
	}
	reviewer, tester := root.Subagents[0], root.Subagents[1]
	if reviewer.Name != "reviewer" || tester.Name != "tester" || len(reviewer.Subagents) != 2 || reviewer.Subagents[0] != reviewer || reviewer.Subagents[1] != tester || len(tester.Subagents) != 0 {
		t.Fatal("file graph identity/order changed")
	}
	if root.Parameters.SystemPrompt != "" || root.Parameters.ToolTimeout != 7*time.Second || root.Parameters.MaxModelCalls != 8 || !reflect.DeepEqual(toolNames(root), []string{"bash"}) {
		t.Fatalf("root overrides: %+v", root.Parameters)
	}
	if reviewer.Parameters.SystemPrompt != "Review guidance.\n" || reviewer.Parameters.MaxModelCalls != 5 || len(reviewer.Tools) != 0 || len(reviewer.Skills) != 0 || reviewer.Parameters.ToolTimeout != 60*time.Second {
		t.Fatalf("reviewer overrides: %+v", reviewer)
	}
	if tester.Parameters.SystemPrompt != "Baseline guidance" || tester.Parameters.MaxModelCalls != 8 || tester.Parameters.ModelTimeout != 3*time.Second || !reflect.DeepEqual(toolNames(tester), []string{"read"}) || len(tester.Skills) != 1 || tester.Skills[0].Name != "selected" {
		t.Fatalf("grandchild inherited parent/root instead of baseline: %+v", tester)
	}
	tools[0] = "write"
	writeHarnessFile(t, dir, ".zenloop/config.yaml", "system_prompt: changed on disk\n")
	if !reflect.DeepEqual(toolNames(root), []string{"bash"}) || tester.Parameters.SystemPrompt != "Baseline guidance" {
		t.Fatal("source edits changed loaded configuration")
	}
}

func TestLoadSessionRejectsInvalidDiscoveryBeforeBinding(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files map[string]string
	}{
		{"empty root", map[string]string{".zenloop/config.yaml": ""}},
		{"duplicate names", map[string]string{".zenloop/agents/a.md": "---\nname: same\ndescription: A\nsubagents: []\n---\n", ".zenloop/agents/b.md": "---\nname: same\ndescription: B\nsubagents: []\n---\n"}},
		{"unknown root subagent", map[string]string{".zenloop/config.yaml": "subagents: [compiled-only]\n"}},
		{"unknown skill", map[string]string{".zenloop/config.yaml": "skills: [missing]\n"}},
		{"invalid unselected file", map[string]string{".zenloop/agents/unused.md": "not frontmatter"}},
		{"invalid unselected settings", map[string]string{".zenloop/agents/unused.md": "---\nname: unused\ndescription: Unused\ntools: [unknown]\n---\n"}},
		{"unresolved unselected reference", map[string]string{".zenloop/agents/unused.md": "---\nname: unused\ndescription: Unused\nsubagents: [missing]\n---\n"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for path, body := range tc.files {
				writeHarnessFile(t, dir, path, body)
				if body == "" {
					if err := os.WriteFile(filepath.Join(dir, path), nil, 0600); err != nil {
						t.Fatal(err)
					}
				}
			}
			recorder := &modelRecorder{}
			cfg, err := loadEffectiveSession(t, t.Context(), codeyaml.SessionConfig{WorkingDir: dir, RootOverrides: rootModelOverride("test"), ResolveModel: recorder.factory})
			var configErr *sdk.ConfigError
			if !errors.As(err, &configErr) || cfg.Root != nil || len(recorder.selections) != 0 {
				t.Fatalf("invalid discovery: config=%+v, err=%v, selections=%+v", cfg, err, recorder.selections)
			}
		})
	}
}

func TestLoadSessionBoundsAndEncoding(t *testing.T) {
	for _, path := range []string{".zenloop/config.yaml", ".zenloop/agents/unused.md"} {
		for _, mode := range []string{"oversized", "invalid UTF-8"} {
			t.Run(path+"/"+mode, func(t *testing.T) {
				dir := t.TempDir()
				payload := strings.Repeat("x", 1<<20)
				if mode == "invalid UTF-8" {
					payload = "\xff"
				}
				body := "system_prompt: |\n  " + payload + "\n"
				if strings.HasSuffix(path, ".md") {
					body = "---\nname: unused\ndescription: Unused\nsubagents: []\n---\n" + payload
				}
				writeHarnessFile(t, dir, path, body)
				recorder := &modelRecorder{}
				_, err := loadEffectiveSession(t, t.Context(), codeyaml.SessionConfig{WorkingDir: dir, RootOverrides: rootModelOverride("test"), ResolveModel: recorder.factory})
				if err == nil || !strings.Contains(err.Error(), path) || len(recorder.selections) != 0 {
					t.Fatalf("invalid text accepted: %v", err)
				}
			})
		}
	}
}

func TestLoadSessionHostSymlinkDiscovery(t *testing.T) {
	for _, source := range []string{"config", "agent file", "agent directory", "skills directory"} {
		t.Run(source, func(t *testing.T) {
			dir, outside := t.TempDir(), t.TempDir()
			if err := os.MkdirAll(filepath.Join(dir, ".zenloop", "agents"), 0700); err != nil {
				t.Fatal(err)
			}
			target := writeHarnessFile(t, outside, "config.yaml", testfixture.RootYAML("model: {id: outside}\nsystem_prompt: External guidance\n"))
			link := filepath.Join(dir, ".zenloop", "config.yaml")
			switch source {
			case "agent file":
				target = writeHarnessFile(t, outside, "worker.md", "---\nname: worker\ndescription: Worker\nmodel: {id: test}\ncompaction: {enabled: false}\nsubagents: []\n---\n")
				link = filepath.Join(dir, ".zenloop", "agents", "worker.md")
			case "agent directory":
				target = filepath.Dir(writeHarnessFile(t, outside, "agents/worker.md", "---\nname: worker\ndescription: Worker\nmodel: {id: test}\ncompaction: {enabled: false}\n---\n"))
				link = filepath.Join(dir, ".zenloop", "agents")
				if err := os.Remove(link); err != nil {
					t.Fatal(err)
				}
			case "skills directory":
				writeHarnessFile(t, outside, "skills/example/SKILL.md", "---\nname: example\ndescription: Example\n---\nPRIVATE")
				target = filepath.Join(outside, "skills")
				link = filepath.Join(dir, ".agents", "skills")
				if err := os.MkdirAll(filepath.Dir(link), 0700); err != nil {
					t.Fatal(err)
				}
			}
			relative, err := filepath.Rel(filepath.Dir(link), target)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(relative, link); err != nil {
				t.Fatal(err)
			}
			recorder := &modelRecorder{}
			overrides := rootModelOverride("test")
			if source == "agent file" || source == "agent directory" {
				overrides.Subagents = valuePointer([]string{"worker"})
			}
			if source == "skills directory" {
				overrides.Skills = valuePointer([]string{"example"})
			}
			cfg, err := loadEffectiveSession(t, t.Context(), codeyaml.SessionConfig{WorkingDir: dir, RootOverrides: overrides, ResolveModel: recorder.factory})
			if err != nil || len(recorder.selections) == 0 || recorder.generated.Load() != 0 {
				t.Fatalf("host discovery failed: %v", err)
			}
			switch source {
			case "config":
				if cfg.Root.Parameters.SystemPrompt != "External guidance" {
					t.Fatal("external config not loaded")
				}
			case "agent file", "agent directory":
				if len(cfg.Root.Subagents) != 1 || cfg.Root.Subagents[0].Name != "worker" {
					t.Fatal("external agent not loaded")
				}
			case "skills directory":
				if len(cfg.Root.Skills) != 1 || cfg.Root.Skills[0].Name != "example" {
					t.Fatal("external skill not loaded")
				}
			}
		})
	}
	t.Run("contained symlinks", func(t *testing.T) {
		dir := t.TempDir()
		writeHarnessFile(t, dir, "configuration.yaml", testfixture.RootYAML("model: {id: baseline}\nsubagents: [worker]\n"))
		writeHarnessFile(t, dir, "worker-source.md", "---\nname: worker\ndescription: Worker\nmodel: {id: test}\ncompaction: {enabled: false}\nsubagents: []\n---\n")
		if err := os.MkdirAll(filepath.Join(dir, ".zenloop", "agents"), 0700); err != nil {
			t.Fatal(err)
		}
		for link, target := range map[string]string{".zenloop/config.yaml": "../configuration.yaml", ".zenloop/agents/alias.md": "../../worker-source.md"} {
			if err := os.Symlink(target, filepath.Join(dir, link)); err != nil {
				t.Fatal(err)
			}
		}
		recorder := &modelRecorder{}
		cfg, err := loadEffectiveSession(t, t.Context(), codeyaml.SessionConfig{WorkingDir: dir, ResolveModel: recorder.factory})
		if err != nil || len(cfg.Root.Subagents) != 1 || cfg.Root.Subagents[0].Name != "worker" {
			t.Fatalf("contained source: %+v, %v", cfg, err)
		}
	})
}

func TestHarnessCustomizationAndSkillReads(t *testing.T) {
	dir := t.TempDir()
	writeHarnessFile(t, dir, ".zenloop/config.yaml", "model: {id: test}\nsystem_prompt: YAML guidance\ntools: [read]\nskills: [selected]\n")
	skillPath := writeHarnessFile(t, dir, ".agents/skills/selected/SKILL.md", "---\nname: selected\ndescription: Selected skill\n---\nINITIAL PRIVATE BODY")
	writeHarnessFile(t, dir, "input.txt", "workspace content")
	calls := 0
	client := harnessModel(func(_ context.Context, req model.Request) (model.Response, error) {
		calls++
		if !strings.Contains(req.SystemPrompt(), "<system-prompt>\nCUSTOM GUIDANCE\n</system-prompt>") || !strings.Contains(req.SystemPrompt(), "skills://") || strings.Contains(req.SystemPrompt(), "PRIVATE BODY") || req.Tools().Len() != 3 || req.Tools().At(0).Name() != "read" || req.Tools().At(1).Name() != "spawn_agent" || req.Tools().At(2).Name() != "load_skill" || req.Messages().At(0).Role() != model.User {
			return model.Response{}, fmt.Errorf("root request: %+v", req)
		}
		if calls > 1 {
			results := req.Messages().At(req.Messages().Len() - 1).ToolResults()
			if results.Len() != 1 || (results.At(0).HasError()) {
				return model.Response{}, fmt.Errorf("tool results: %+v", results)
			}
			if calls == 2 && !strings.Contains(results.At(0).Data().String(), "UPDATED PRIVATE BODY") {
				return model.Response{}, fmt.Errorf("skill not loaded on demand: %q", results.At(0).Data())
			}
			var read struct{ Text string }
			if err := results.At(0).Data().Decode(&read); err != nil {
				return model.Response{}, err
			}
			if calls == 3 && read.Text != "1: workspace content\n" {
				return model.Response{}, fmt.Errorf("wrong read: %q", results.At(0).Data())
			}
		}
		switch calls {
		case 1:
			return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "skill", Name: "load_skill", Arguments: json.RawMessage(`{"name":"selected"}`)})}}), StopReason: model.ToolCalls}, nil
		case 2:
			return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "read", Name: "read", Arguments: json.RawMessage(`{"path":"input.txt"}`)})}}), StopReason: model.ToolCalls}, nil
		case 3:
			return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"}), StopReason: model.Complete}, nil
		default:
			return model.Response{}, errors.New("extra model request")
		}
	})
	cfg, err := codeyaml.LoadSession(t.Context(), codeyaml.SessionConfig{WorkingDir: dir, ResolveModel: func(context.Context, code.ModelDefinition) (model.Model, error) { return client, nil }})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 0 || cfg.Root.Parameters.SystemPrompt != "YAML guidance" || cfg.Root.Callbacks.SystemPrompt != nil {
		t.Fatal("loader executed or changed guidance")
	}
	if err := os.WriteFile(skillPath, []byte("---\nname: selected\ndescription: Selected skill\n---\nUPDATED PRIVATE BODY"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg.Root.Callbacks.SystemPrompt = func(sdk.PromptContext) (string, error) { return "CUSTOM GUIDANCE", nil }
	cfg.Root.Subagents = append(cfg.Root.Subagents, &sdk.Agent{Name: "go-helper", Description: "Compiled helper", Parameters: agentctx.AgentParameters{Model: client}})
	session, err := sdk.NewSession(t.Context(), cfg.Root, cfg.Config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close(context.Background()) })
	err = session.Start("task")
	if err != nil {
		t.Fatal(err)
	}
	result, err := session.Wait(t.Context())
	if err != nil || result.Text != "done" || calls != 3 || len(session.Agents()) != 1 {
		t.Fatalf("root run: %+v, %v, calls %d", result, err, calls)
	}
}

func TestHarnessConstructionFailures(t *testing.T) {
	sentinel := errors.New("callback failed")
	for _, mode := range []string{"nil context", "unknown provider", "missing model", "child missing baseline model", "callback error", "nil model", "canceled before load", "canceled by callback"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			options := codeyaml.SessionConfig{WorkingDir: t.TempDir(), TranscriptDir: t.TempDir(), RootOverrides: rootModelOverride("test")}
			var wantErr error
			options.ResolveModel = func(context.Context, code.ModelDefinition) (model.Model, error) { return harnessModel(nil), nil }
			switch mode {
			case "nil context":
				ctx = nil
			case "unknown provider":
				options.ResolveModel = nil
				options.RootOverrides.Model.Client = new("unknown-provider")
			case "missing model":
				options.RootOverrides = agentrecipe.AgentConfigUpdate{}
			case "child missing baseline model":
				writeHarnessFile(t, options.WorkingDir, ".zenloop/config.yaml", "subagents: [worker]\n")
				writeHarnessFile(t, options.WorkingDir, ".zenloop/agents/worker.md", "---\nname: worker\ndescription: Worker\nsubagents: []\n---\n")
			case "callback error":
				wantErr = sentinel
				options.ResolveModel = func(context.Context, code.ModelDefinition) (model.Model, error) { return nil, sentinel }
			case "nil model":
				options.ResolveModel = func(context.Context, code.ModelDefinition) (model.Model, error) { return nil, nil }
			case "canceled before load":
				wantErr = context.Canceled
				cancel()
			case "canceled by callback":
				wantErr = context.Canceled
				options.ResolveModel = func(context.Context, code.ModelDefinition) (model.Model, error) {
					cancel()
					return harnessModel(nil), nil
				}
			}
			session, err := codeyaml.NewSession(ctx, options)
			if session != nil {
				_ = session.Close(context.Background())
				t.Fatal("failed load published session")
			}
			var configErr *sdk.ConfigError
			if !errors.As(err, &configErr) || (wantErr != nil && !errors.Is(err, wantErr)) {
				t.Fatalf("construction: %v; want %v", err, wantErr)
			}
			entries, readErr := os.ReadDir(options.TranscriptDir)
			if readErr != nil || len(entries) != 0 {
				t.Fatalf("failed load created transcript: %v, %v", entries, readErr)
			}
		})
	}
}

func TestLoadSessionMutualReferences(t *testing.T) {
	dir := t.TempDir()
	writeHarnessFile(t, dir, ".zenloop/config.yaml", "model: {id: baseline}\nsubagents: [a]\n")
	writeHarnessFile(t, dir, ".zenloop/agents/a.md", "---\nname: a\ndescription: A\nsubagents: [b]\n---\n")
	writeHarnessFile(t, dir, ".zenloop/agents/b.md", "---\nname: b\ndescription: B\nsubagents: [a]\n---\n")
	recorder := &modelRecorder{limit: 4}
	cfg, err := loadEffectiveSession(t, t.Context(), codeyaml.SessionConfig{WorkingDir: dir, ResolveModel: recorder.factory})
	if err != nil {
		t.Fatal(err)
	}
	a := cfg.Root.Subagents[0]
	if len(a.Subagents) != 1 || a.Subagents[0].Name != "b" || a.Subagents[0].Subagents[0] != a || len(recorder.selections) != 3 || recorder.generated.Load() != 0 {
		t.Fatal("mutual file reference was not preserved or was bound repeatedly")
	}
}

func TestLoadSessionRejectsWrongFileKinds(t *testing.T) {
	for _, path := range []string{".zenloop/config.yaml", ".zenloop/agents", ".agents/skills"} {
		t.Run(path, func(t *testing.T) {
			dir := t.TempDir()
			if path == ".zenloop/config.yaml" {
				if err := os.MkdirAll(filepath.Join(dir, path), 0700); err != nil {
					t.Fatal(err)
				}
			} else {
				writeHarnessFile(t, dir, path, "regular file instead of directory")
			}
			recorder := &modelRecorder{}
			_, err := loadEffectiveSession(t, t.Context(), codeyaml.SessionConfig{WorkingDir: dir, RootOverrides: rootModelOverride("test"), ResolveModel: recorder.factory})
			if err == nil || len(recorder.selections) != 0 {
				t.Fatalf("wrong file kind accepted: %v", err)
			}
		})
	}
}

func TestLoadSessionRejectsCallbackCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cfg, err := loadEffectiveSession(t, ctx, codeyaml.SessionConfig{
		WorkingDir: t.TempDir(), RootOverrides: rootModelOverride("test"),
		ResolveModel: func(context.Context, code.ModelDefinition) (model.Model, error) {
			cancel()
			return harnessModel(nil), nil
		},
	})
	var configErr *sdk.ConfigError
	if cfg.Root != nil || !errors.Is(err, context.Canceled) || !errors.As(err, &configErr) {
		t.Fatalf("loader returned usable configuration after cancellation: %+v, %v", cfg, err)
	}
}

// loadEffectiveSession inspects selections through the public runtime preparation.
func loadEffectiveSession(t *testing.T, ctx context.Context, cfg codeyaml.SessionConfig) (code.SessionSetup, error) {
	t.Helper()
	setup, err := codeyaml.LoadSession(ctx, cfg)
	if err != nil {
		return setup, err
	}
	session, err := sdk.NewSession(ctx, setup.Root, setup.Config)
	if err != nil {
		return code.SessionSetup{}, err
	}
	defer session.Close(context.Background())
	setup.Root = session.EffectiveDefinition()
	return setup, nil
}

func TestReloadRebindsSkillAssignmentsWithoutGrantingNewDiscoveredSkills(t *testing.T) {
	dir := t.TempDir()
	writeConfig := func(skills string) {
		writeHarnessFile(t, dir, ".zenloop/config.yaml", "model: {id: test}\ncompaction: {enabled: false}\nskills: "+skills+"\n")
	}
	writeConfig("[first]")
	writeHarnessFile(t, dir, ".agents/skills/first/SKILL.md", "---\nname: first\ndescription: First\n---\nFirst body")
	s, err := codeyaml.NewSession(t.Context(), codeyaml.SessionConfig{WorkingDir: dir, Model: harnessModel(func(_ context.Context, r model.Request) (model.Response, error) {
		for i := r.Messages().Len() - 1; i >= 0; i-- {
			message := r.Messages().At(i)
			if results := message.ToolResults(); results.Len() == 1 {
				result := results.At(0)
				text := "denied"
				if !result.HasError() {
					text = result.Data().String()
				}
				return model.Response{StopReason: model.Complete, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: text})}, nil
			}
			if strings.HasPrefix(message.Text(), "skills://") || strings.HasPrefix(message.Text(), ".agents/skills/") {
				args, err := json.Marshal(map[string]string{"path": message.Text()})
				if err != nil {
					return model.Response{}, err
				}
				call := model.NewToolCall(model.ToolCallInput{ID: "read-skill", Name: "read", Arguments: args})
				return model.Response{StopReason: model.ToolCalls, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{call}})}, nil
			}
		}
		return model.Response{}, errors.New("idle reload must not invoke inference")
	})})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	check := func(names ...string) {
		t.Helper()
		var got []string
		for _, def := range s.EffectiveDefinition().Skills {
			got = append(got, def.Name)
		}
		if !reflect.DeepEqual(got, names) {
			t.Fatalf("effective skills %v, want %v", got, names)
		}
	}
	reload := func() {
		t.Helper()
		op, err := s.Reload(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := op.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	read := func(name, want string) {
		t.Helper()
		for _, prefix := range []string{"skills://", ".agents/skills/"} {
			path := prefix + name + "/SKILL.md"
			task, err := s.StartInputTask(sdk.UserMessage{Text: path})
			if err != nil {
				t.Fatal(err)
			}
			if result, err := task.Wait(t.Context()); err != nil || !strings.Contains(result.Text, want) {
				t.Fatalf("reading %s returned %q, %v; want %q", path, result.Text, err, want)
			}
		}
	}
	check("first")
	writeHarnessFile(t, dir, ".agents/skills/second/SKILL.md", "---\nname: second\ndescription: Second\n---\nSecond body")
	reload()
	check("first")
	read("first", "First body")
	read("second", "denied")
	if len(s.Definition().Skills) != 2 {
		t.Fatal("trusted catalog did not register the new skill")
	}
	writeConfig("[second]")
	reload()
	check("second")
	read("first", "denied")
	read("second", "Second body")
	writeConfig("[]")
	reload()
	check()
	read("second", "denied")
	if s.Capabilities().Tools["load_skill"] {
		t.Fatal("loader retained after clearing assignments")
	}
}

func TestModelReloadFailureKeepsDiscoveryDiagnosticsHostOnly(t *testing.T) {
	dir := t.TempDir()
	writeHarnessFile(t, dir, ".zenloop/config.yaml", "model: {id: test}\ncompaction: {enabled: false}\ntools: [reload]\n")
	const hidden = "private-skill"
	calls := 0
	m := harnessModel(func(_ context.Context, r model.Request) (model.Response, error) {
		calls++
		switch calls {
		case 1:
			call := model.NewToolCall(model.ToolCallInput{ID: "reload", Name: "reload", Arguments: json.RawMessage(`{}`)})
			return model.Response{StopReason: model.ToolCalls, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{call}})}, nil
		case 2:
			var sawNotice bool
			for _, message := range r.Messages().All() {
				if strings.Contains(message.Text(), hidden) {
					return model.Response{}, errors.New("reload exposed unassigned skill name")
				}
				sawNotice = sawNotice || strings.Contains(message.Text(), "previous configuration remains active")
			}
			if !sawNotice {
				return model.Response{}, errors.New("reload failure had no model notice")
			}
			return model.Response{StopReason: model.Complete, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "checked"})}, nil
		default:
			return model.Response{}, errors.New("unexpected model request")
		}
	})
	s, err := codeyaml.NewSession(t.Context(), codeyaml.SessionConfig{WorkingDir: dir, Model: m})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	writeHarnessFile(t, dir, ".agents/skills/"+hidden+"/SKILL.md", "invalid frontmatter")
	op, err := s.Reload(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := op.Wait(t.Context()); err == nil || !strings.Contains(err.Error(), hidden) {
		t.Fatalf("host reload lacked diagnostics: %v", err)
	}
	if err := s.Start("try reload"); err != nil {
		t.Fatal(err)
	}
	if result, err := s.Wait(t.Context()); err != nil || result.Text != "checked" {
		t.Fatalf("model reload verification: %+v, %v", result, err)
	}
}
