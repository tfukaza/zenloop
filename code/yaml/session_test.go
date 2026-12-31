package yaml_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/code/internal/testfixture"
	agentrecipe "github.com/tfukaza/zenloop/code/recipe"
	codeyaml "github.com/tfukaza/zenloop/code/yaml"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/capability"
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

type harnessModel func(context.Context, model.Request) (model.Response, error)

func (harnessModel) ModelID() string                                   { return "test" }
func (harnessModel) InputContextWindow(context.Context) (int64, error) { return 128000, nil }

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
	return agentrecipe.AgentConfigUpdate{Model: agentrecipe.ModelOverrides{ID: new(id)}}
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
	if cfg.Root.Parameters.RunEnd != agentctx.RunEndIdle {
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
	if len(session.Agents()) != 1 || session.Snapshot().State != sdk.AgentUnassigned || recorder.generated.Load() != 0 {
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
		Model:        agentrecipe.ModelOverrides{Client: new("root-provider"), ID: new("root-model"), MaxOutputTokens: new(4096)},
		SystemPrompt: new(""), Tools: &tools, Limits: agentrecipe.LimitsOverrides{ToolTimeout: new(7 * time.Second)},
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
				overrides.Subagents = new([]string{"worker"})
			}
			if source == "skills directory" {
				overrides.Skills = new([]string{"example"})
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
		if !strings.Contains(req.SystemPrompt(), "<system-prompt>\nCUSTOM GUIDANCE\n</system-prompt>") || strings.Contains(req.SystemPrompt(), "skills://") || strings.Contains(req.SystemPrompt(), "PRIVATE BODY") || req.Tools().Len() != 3 || req.Tools().At(0).Name() != "read" || req.Tools().At(1).Name() != "spawn_agent" || req.Tools().At(2).Name() != "load_skill" || req.Messages().At(0).Role() != model.User {
			return model.Response{}, fmt.Errorf("root request: %+v", req)
		}
		if calls > 1 {
			results := req.Messages().At(req.Messages().Len() - 1).ToolResults()
			if results.Len() != 1 || (results.At(0).HasError()) {
				return model.Response{}, fmt.Errorf("tool results: %+v", results)
			}
			data := results.At(0).Data()
			switch calls {
			case 2:
				if !strings.Contains(data.String(), "Selected skill") || strings.Contains(data.String(), "PRIVATE BODY") {
					return model.Response{}, fmt.Errorf("skill catalog exposed the wrong content: %q", data)
				}
			case 3:
				if !strings.Contains(data.String(), "UPDATED PRIVATE BODY") {
					return model.Response{}, fmt.Errorf("skill not loaded on demand: %q", data)
				}
			case 4:
				var read struct{ Text string }
				if err := data.Decode(&read); err != nil || read.Text != "1: workspace content\n" {
					return model.Response{}, fmt.Errorf("wrong read: %q (%v)", data, err)
				}
			}
		}
		switch calls {
		case 1:
			return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "list", Name: "load_skill", Arguments: json.RawMessage(`{}`)})}}), StopReason: model.ToolCalls}, nil
		case 2:
			return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "skill", Name: "load_skill", Arguments: json.RawMessage(`{"name":"selected"}`)})}}), StopReason: model.ToolCalls}, nil
		case 3:
			return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "read", Name: "read", Arguments: json.RawMessage(`{"path":"input.txt"}`)})}}), StopReason: model.ToolCalls}, nil
		case 4:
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
	if err != nil || result.Text != "done" || calls != 4 || len(session.Agents()) != 1 {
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
		if err := op.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	read := func(name, want string) {
		t.Helper()
		for _, prefix := range []string{"skills://", ".agents/skills/"} {
			path := prefix + name + "/SKILL.md"
			err := s.StartInput(sdk.UserMessage{Text: path})
			task := s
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
	if err := op.Wait(t.Context()); err == nil || !strings.Contains(err.Error(), hidden) {
		t.Fatalf("host reload lacked diagnostics: %v", err)
	}
	if err := s.Start("try reload"); err != nil {
		t.Fatal(err)
	}
	if result, err := s.Wait(t.Context()); err != nil || result.Text != "checked" {
		t.Fatalf("model reload verification: %+v, %v", result, err)
	}
}

func TestYAMLRejectsObsoleteToolsStartupSection(t *testing.T) {
	dir := t.TempDir()
	writeHarnessFile(t, dir, ".zenloop/config.yaml", "system_prompt_sections: [deferred_tools]\n")
	document, err := codeyaml.Load(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	_, err = code.BindSession(t.Context(), document, code.Bindings{WorkingDir: dir, Model: harnessModel(nil)})
	if err == nil || !strings.Contains(err.Error(), `unknown system prompt section "deferred_tools"`) {
		t.Fatalf("obsolete startup section error = %v", err)
	}
}

func TestYAMLAndGoConfigurationEquivalent(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".zenloop"), 0700); err != nil {
		t.Fatal(err)
	}
	text := `session:
  work_limits: {max_background_tools: 2, max_subagents: 3}
  work_queue:
    disable_idle_wakeup: true
    limits: {max_messages: 8, max_bytes: 4096, max_rendered_bytes: 8192}
  policy:
    tools: {deny: [bash]}
defaults:
  tools: [read]
  system_prompt_sections: [skills]
  compaction: {enabled: false}
root:
  name: researcher
  system_prompt: Inspect carefully.
  system_prompt_sections: []
`
	if err := os.WriteFile(filepath.Join(dir, ".zenloop/config.yaml"), []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	parsed, err := codeyaml.Load(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	direct := code.Config{
		Session: code.SessionSettings{
			WorkLimits: sdk.WorkLimits{MaxBackgroundTools: 2, MaxSubagents: 3},
			WorkQueue: sdk.WorkQueueConfig{
				DisableIdleWakeup: true,
				Limits:            sdk.WorkQueueLimits{MaxMessages: 8, MaxBytes: 4096, MaxRenderedBytes: 8192},
			},
			Policy: capability.Policy{Tools: capability.Rules{Deny: []string{"bash"}}},
		},
		Defaults: agentrecipe.AgentConfigUpdate{
			Tools: new([]string{"read"}), SystemPromptSections: new([]string{"skills"}),
			Compaction: agentrecipe.CompactionOverrides{Enabled: new(false)},
		},
		Root: agentrecipe.AgentConfigUpdate{Name: new("researcher"), SystemPrompt: new("Inspect carefully."), SystemPromptSections: new([]string{})},
	}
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
		if got, want := setup.Config.WorkQueue, direct.Session.WorkQueue; got != want {
			t.Fatalf("work queue settings = %+v, want %+v", got, want)
		}
		if sections := setup.Root.Parameters.SystemPromptSections; len(sections) != 0 {
			t.Fatalf("explicit empty list must clear inherited sections: %v", sections)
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
	if len(requests) != 2 || requests[0].SystemPrompt() != requests[1].SystemPrompt() {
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

type windowModel struct {
	summaryInput               int64
	window                     int64
	count                      int64
	primaryCalls, summaryCalls int
}

func (m *windowModel) ModelID() string                                   { return "custom-window-model" }
func (m *windowModel) InputContextWindow(context.Context) (int64, error) { return m.window, nil }
func (m *windowModel) CountInputTokens(_ context.Context, r model.Request) (model.TokenCount, error) {
	if strings.Contains(r.SystemPrompt(), "structured conversation checkpoint") {
		tokens := int64(8500)
		if m.summaryInput > 0 {
			tokens = m.summaryInput
		}
		return model.TokenCount{Known: true, Tokens: tokens}, nil
	}
	if strings.HasPrefix(r.Messages().At(0).Text(), "[Conversation checkpoint]") {
		return model.TokenCount{Known: true, Tokens: 4000}, nil
	}
	return model.TokenCount{Known: true, Tokens: m.count}, nil
}
func (m *windowModel) Generate(_ context.Context, r model.Request) (model.Response, error) {
	text := "done"
	if strings.Contains(r.SystemPrompt(), "structured conversation checkpoint") {
		m.summaryCalls++
		text = "checkpoint"
	} else {
		m.primaryCalls++
	}
	return model.Response{StopReason: model.Complete, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: text})}, nil
}

func TestCoderCompactionDefaultsToEightyPercent(t *testing.T) {
	for _, tc := range []struct {
		name          string
		window, count int64
		section       string
		wantSummary   int
	}{
		{"at threshold", 10000, 8000, "", 0},
		{"above threshold", 10000, 8001, "", 1},
		{"different model window", 20000, 8500, "", 0},
		{"explicit threshold", 10000, 8500, "compaction: {input_window_tokens: 9000}\n", 0},
		{"disabled", 10000, 9000, "compaction: {enabled: false}\n", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeHarnessFile(t, dir, ".zenloop/config.yaml", "tools: []\n"+tc.section)
			m := &windowModel{window: tc.window, count: tc.count}
			s, err := codeyaml.NewSession(t.Context(), codeyaml.SessionConfig{WorkingDir: dir, Model: m})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Close(context.Background()) })
			err = s.Start(strings.Repeat("input", 6200))
			if err != nil {
				t.Fatal(err)
			}
			if _, err = s.Wait(t.Context()); err != nil {
				t.Fatal(err)
			}
			if m.summaryCalls != tc.wantSummary || m.primaryCalls != 1 {
				t.Fatalf("summary=%d primary=%d", m.summaryCalls, m.primaryCalls)
			}
		})
	}
}

type unknownWindowModel struct{ windowModel }

func (*unknownWindowModel) InputContextWindow(context.Context) (int64, error) { return 0, nil }
func TestUnknownModelWindowRequiresOverride(t *testing.T) {
	for _, tc := range []struct {
		name, config string
		wantError    bool
	}{
		{"missing", "", true},
		{"model override", "model: {input_context_window_tokens: 10000}\n", false},
		{"threshold override", "compaction: {input_window_tokens: 10000}\n", false},
		{"disabled", "compaction: {enabled: false}\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeHarnessFile(t, dir, ".zenloop/config.yaml", "tools: []\n"+tc.config)
			m := &unknownWindowModel{windowModel: windowModel{count: 8500}}
			s, err := codeyaml.NewSession(t.Context(), codeyaml.SessionConfig{WorkingDir: dir, Model: m})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Close(context.Background()) })
			err = s.Start(strings.Repeat("input", 6000))
			if err != nil {
				t.Fatal(err)
			}
			_, err = s.Wait(t.Context())
			if (err != nil) != tc.wantError {
				t.Fatalf("unexpected error: %v", err)
			}
			wantSummaries := 0
			if tc.name == "model override" {
				wantSummaries = 1
			}
			if m.summaryCalls != wantSummaries {
				t.Fatalf("override summary calls=%d want %d", m.summaryCalls, wantSummaries)
			}
			if tc.wantError && (!strings.Contains(err.Error(), "input_context_window_tokens") || !strings.Contains(err.Error(), m.ModelID()) || m.primaryCalls != 0) {
				t.Fatalf("missing actionable metadata error: %v", err)
			}
		})
	}
}

type switchedWindowModel struct{ *windowModel }

func (switchedWindowModel) ModelID() string { return "switched-window-model" }

func TestCoderWindowTracksEffectiveModel(t *testing.T) {
	dir := t.TempDir()
	first := &windowModel{window: 10000, count: 8500}
	second := switchedWindowModel{&windowModel{window: 20000, count: 8500}}
	loaded, err := codeyaml.LoadSession(t.Context(), codeyaml.SessionConfig{
		WorkingDir: dir, Model: first,
		RootOverrides: agentrecipe.AgentConfigUpdate{Model: agentrecipe.ModelOverrides{InputContextWindowTokens: new(int64(10000))}},
	})
	if err != nil {
		t.Fatal(err)
	}
	loaded.Root.Callbacks.Configure = func(sdk.ConfigurationContext) (sdk.AgentUpdate, error) {
		var m model.Model = second
		return sdk.AgentUpdate{Parameters: sdk.AgentParametersUpdate{Model: &m}}, nil
	}
	s, err := sdk.NewSession(t.Context(), loaded.Root, loaded.Config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	err = s.Start(strings.Repeat("x", 30000))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if first.primaryCalls != 0 || first.summaryCalls != 0 || second.primaryCalls != 1 || second.summaryCalls != 0 {
		t.Fatal("automatic budget captured baseline model")
	}
}

func TestQueuedModelUpdateChangesDefaultSummaryCeiling(t *testing.T) {
	first := &windowModel{window: 10000, count: 8500}
	second := &windowModel{window: 20000, count: 17000, summaryInput: 18500}
	noTools := []string{}
	s, err := codeyaml.NewSession(t.Context(), codeyaml.SessionConfig{WorkingDir: t.TempDir(), Model: first, RootOverrides: agentrecipe.AgentConfigUpdate{Tools: &noTools}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	err = s.Start(strings.Repeat("x", 30000))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := s.EditContext(t.Context(), func(c sdk.ContextEditContext) error {
		// Remove the earlier checkpoint so this fixture's native counter can
		// distinguish an incoming request from a newly verified replacement.
		window, err := c.Editor.Window()
		if err != nil {
			return err
		}
		if err := c.Editor.Remove(window.At(0).ID); err != nil {
			return err
		}
		_, err = c.Editor.AppendUser(strings.Repeat("y", 30000))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var selected model.Model = second
	op, err := s.Update(t.Context(), sdk.AgentUpdate{Parameters: sdk.AgentParametersUpdate{Model: &selected}})
	if err != nil {
		t.Fatal(err)
	}
	err = op.Wait(t.Context())
	if err == nil {
		err = s.Start("Continue with the updated configuration.")
	}
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if first.summaryCalls != 1 || second.summaryCalls != 1 || second.primaryCalls != 1 {
		t.Fatalf("budget did not follow effective model: first=%+v second=%+v", first, second)
	}
}

func TestExplicitThresholdRemainsFixedAfterModelChange(t *testing.T) {
	first := &windowModel{window: 10000, count: 8500}
	second := &windowModel{window: 20000, count: 17000}
	loaded, err := codeyaml.LoadSession(t.Context(), codeyaml.SessionConfig{WorkingDir: t.TempDir(), Model: first, RootOverrides: agentrecipe.AgentConfigUpdate{Compaction: agentrecipe.CompactionOverrides{InputWindowTokens: new(int64(18000))}}})
	if err != nil {
		t.Fatal(err)
	}
	loaded.Root.Callbacks.Configure = func(sdk.ConfigurationContext) (sdk.AgentUpdate, error) {
		var selected model.Model = second
		return sdk.AgentUpdate{Parameters: sdk.AgentParametersUpdate{Model: &selected}}, nil
	}
	s, err := sdk.NewSession(t.Context(), loaded.Root, loaded.Config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	err = s.Start(strings.Repeat("x", 80000))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if second.summaryCalls != 0 || second.primaryCalls != 1 {
		t.Fatal("explicit threshold replaced by automatic threshold")
	}
}

func TestSeparateSummaryModelUsesItsOwnMetadata(t *testing.T) {
	for _, tc := range []struct {
		name               string
		reported, override int64
		wantError          bool
	}{
		{"known", 12000, 0, false},
		{"unknown", 0, 0, true},
		{"explicit", 0, 12000, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			main := &windowModel{window: 10000, count: 8500}
			summary := &windowModel{window: tc.reported, summaryInput: 11000}
			cfg := codeyaml.SessionConfig{WorkingDir: t.TempDir(), Model: main, ResolveModel: func(context.Context, code.ModelDefinition) (model.Model, error) { return summary, nil }, RootOverrides: agentrecipe.AgentConfigUpdate{Compaction: agentrecipe.CompactionOverrides{Model: agentrecipe.ModelOverrides{ID: new("summary")}}}}
			if tc.override > 0 {
				cfg.RootOverrides.Compaction.Model.InputContextWindowTokens = &tc.override
			}
			s, err := codeyaml.NewSession(t.Context(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Close(context.Background()) })
			err = s.Start(strings.Repeat("x", 30000))
			if err != nil {
				t.Fatal(err)
			}
			_, err = s.Wait(t.Context())
			if (err != nil) != tc.wantError {
				t.Fatalf("unexpected error: %v", err)
			}
			if tc.wantError {
				if main.primaryCalls != 0 || summary.summaryCalls != 0 {
					t.Fatal("inference before rejecting unknown summary window")
				}
			} else if summary.summaryCalls != 1 || main.primaryCalls != 1 {
				t.Fatal("separate summary did not use own input ceiling")
			}
		})
	}
}

func TestTinyAutomaticModelWindowFailsBeforeInference(t *testing.T) {
	for _, window := range []int64{1, 2, 3} {
		m := &windowModel{window: window}
		s, err := codeyaml.NewSession(t.Context(), codeyaml.SessionConfig{WorkingDir: t.TempDir(), Model: m})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close(context.Background()) })
		err = s.Start("hello")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = s.Wait(t.Context()); err == nil || m.primaryCalls != 0 {
			t.Fatalf("unusable window=%d: %v", window, err)
		}
	}
}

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
	writeHarnessFile(t, dir, ".zenloop/config.yaml", "model: {id: primary}\ntools: []\ncompaction:\n  enabled: true\n  input_window_tokens: 96000\n  model: {id: summary}\n  summary_input_window_tokens: 64000\n")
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
	for _, section := range []string{"enabled: true, input_window_tokens: -1", "mystery: 1", "enabled: true, input_window_tokens: 1000, target_tokens: 2000"} {
		t.Run(section, func(t *testing.T) {
			dir := t.TempDir()
			writeHarnessFile(t, dir, ".zenloop/config.yaml", "compaction: {"+section+"}\n")
			if _, err := codeyaml.LoadCompaction(t.Context(), codeyaml.SessionConfig{WorkingDir: dir}); err == nil {
				t.Fatal("invalid configuration accepted")
			}
		})
	}
	dir := t.TempDir()
	writeHarnessFile(t, dir, ".zenloop/config.yaml", "model: {id: fake}\ntools: []\nsubagents: [child]\ncompaction: {enabled: true, input_window_tokens: 1000}\n")
	writeHarnessFile(t, dir, ".zenloop/agents/child.md", "---\nname: child\ndescription: child\nsubagents: []\ncompaction: {enabled: false}\n---\nChild prompt\n")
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
	writeHarnessFile(t, dir, ".zenloop/config.yaml", "tools: []\ncompaction: {enabled: true, input_window_tokens: 10000}\n")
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
	op, err := reloadForTest(t.Context(), s)
	if err != nil {
		t.Fatal(err)
	}
	err = op.Wait(t.Context())
	if err == nil {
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
	writeHarnessFile(t, dir, ".zenloop/config.yaml", "tools: []\ncompaction: {enabled: false}\n")
	cfg.ManageContext = nil
	op, err = reloadForTest(t.Context(), s)
	if err != nil {
		t.Fatal(err)
	}
	err = op.Wait(t.Context())
	if err == nil {
		err = s.Start("Continue with the updated configuration.")
	}
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if s.Definition().Callbacks.ManageContext == nil || calls != 2 {
		t.Fatal("reload did not preserve captured host compaction override")
	}
	writeHarnessFile(t, dir, ".zenloop/config.yaml", "compaction: {enabled: true, input_window_tokens: 1}\n")
	if _, err := reloadForTest(t.Context(), s); err == nil || !strings.Contains(err.Error(), "compaction") {
		t.Fatalf("invalid reload: %v", err)
	}
}

func TestProjectLayout(t *testing.T) {
	t.Run("YAML agent", func(t *testing.T) {
		dir := t.TempDir()
		writeHarnessFile(t, dir, ".agent/notes", "unrelated")
		writeHarnessFile(t, dir, ".zenloop/agents/reviewer.yaml", "version: 1\nkind: Agent\nname: reviewer\nsystem_prompt: Review carefully.\n")
		cfg, err := codeyaml.Load(t.Context(), dir)
		if err != nil {
			t.Fatal(err)
		}
		got := cfg.Agents["reviewer"].SystemPrompt
		if got == nil || *got != "Review carefully." {
			t.Fatalf("reviewer prompt = %v", got)
		}
	})
	for _, tc := range []struct{ old, destination string }{
		{".agent/config.yaml", ".zenloop/config.yaml"},
		{".agent/subagent/review.md", ".zenloop/agents"},
		{".agent/docs/guide.md", ".zenloop/docs"},
		{".agent/skills/review/SKILL.md", ".agents/skills"},
	} {
		t.Run(tc.old, func(t *testing.T) {
			dir := t.TempDir()
			writeHarnessFile(t, dir, ".zenloop/config.yaml", "root: {}\n")
			writeHarnessFile(t, dir, tc.old, "legacy")
			_, err := codeyaml.LoadClientDefinitions(t.Context(), dir)
			if err == nil || !strings.Contains(err.Error(), ".agent/") || !strings.Contains(err.Error(), tc.destination) {
				t.Fatalf("expected migration guidance for %s, got %v", tc.old, err)
			}
		})
	}
}

func TestLoadDeletionPolicy(t *testing.T) {
	for _, root := range []agentctx.RunEndAction{agentctx.RunEndIdle, agentctx.RunEndClose, agentctx.RunEndDelete} {
		t.Run(fmt.Sprint(root), func(t *testing.T) {
			dir := t.TempDir()
			writeHarnessFile(t, dir, ".zenloop/config.yaml", fmt.Sprintf("model: {id: test}\nrun_end: %s\nsubagents: [inherited, retained]\n", root))
			writeHarnessFile(t, dir, ".zenloop/agents/inherited.md", "---\nname: inherited\ndescription: Inherits policy\nsubagents: []\n---\n")
			writeHarnessFile(t, dir, ".zenloop/agents/retained.md", "---\nname: retained\ndescription: Keeps its history\nrun_end: idle\nsubagents: []\n---\n")
			recorder := &modelRecorder{}
			cfg, err := loadEffectiveSession(t, t.Context(), codeyaml.SessionConfig{WorkingDir: dir, ResolveModel: recorder.factory})
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Root.Parameters.RunEnd != root || cfg.Root.Subagents[0].Parameters.RunEnd != root || cfg.Root.Subagents[1].Parameters.RunEnd != agentctx.RunEndIdle {
				t.Fatalf("incorrect inherited policy: %+v", cfg.Root)
			}
		})
	}
	for _, value := range []string{"null", "[true]", "maybe"} {
		t.Run(value, func(t *testing.T) {
			dir := t.TempDir()
			writeHarnessFile(t, dir, ".zenloop/config.yaml", "model: {id: test}\nrun_end: "+value+"\n")
			if _, err := loadEffectiveSession(t, t.Context(), codeyaml.SessionConfig{WorkingDir: dir, Model: harnessModel(func(context.Context, model.Request) (model.Response, error) {
				t.Error("invalid policy invoked model")
				return model.Response{}, nil
			})}); err == nil {
				t.Fatal("invalid policy accepted")
			}
		})
	}
}

func TestReloadCanDisableTaskEndDeletion(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	dir := t.TempDir()
	writeHarnessFile(t, dir, ".zenloop/config.yaml", "run_end: delete\ntools: []\n")
	cfg := codeyaml.SessionConfig{WorkingDir: dir, Model: harnessModel(func(context.Context, model.Request) (model.Response, error) {
		return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"}), StopReason: model.Complete}, nil
	})}
	s, err := codeyaml.NewSession(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(context.Background())
	writeHarnessFile(t, dir, ".zenloop/config.yaml", "run_end: idle\ntools: []\n")
	op, err := reloadForTest(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	err = op.Wait(ctx)
	if err == nil {
		err = s.Start("Continue with the updated configuration.")
	}
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if err = s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if s.Parameters().RunEnd != agentctx.RunEndIdle || s.Snapshot().State != sdk.AgentIdle {
		t.Fatal("reload did not retain root")
	}
}

func TestReloadUsesCurrentHostPathAfterRootReplacement(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	parent := t.TempDir()
	dir := filepath.Join(parent, "workspace")
	writeHarnessFile(t, dir, ".zenloop/config.yaml", "name: initial\ntools: []\ncompaction: {enabled: false}\n")
	calls := 0
	cfg := codeyaml.SessionConfig{WorkingDir: dir, Model: harnessModel(func(_ context.Context, r model.Request) (model.Response, error) {
		calls++
		if calls != 1 || !strings.Contains(r.SystemPrompt(), "Replacement guidance") || strings.Contains(r.SystemPrompt(), "Retained guidance") {
			return model.Response{}, fmt.Errorf("unexpected reload request %d: %s", calls, r.SystemPrompt())
		}
		return model.Response{StopReason: model.Complete, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"})}, nil
	})}
	s, err := codeyaml.NewSession(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	moved := filepath.Join(parent, "moved")
	if err := os.Rename(dir, moved); err != nil {
		t.Fatal(err)
	}
	writeHarnessFile(t, moved, ".zenloop/config.yaml", "name: retained\nsystem_prompt: Retained guidance\ntools: []\ncompaction: {enabled: false}\n")
	writeHarnessFile(t, dir, ".zenloop/config.yaml", "name: replacement\nsystem_prompt: Replacement guidance\ntools: []\ncompaction: {enabled: false}\n")
	op, err := reloadForTest(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	err = op.Wait(ctx)
	if err == nil {
		err = s.Start("Continue with the updated configuration.")
	}
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || s.Name() != "replacement" || s.Parameters().SystemPrompt != "Replacement guidance" {
		t.Fatalf("reload used another root: calls=%d name=%s prompt=%s", calls, s.Name(), s.Parameters().SystemPrompt)
	}
}

func TestModelRefreshUsesCurrentHostPathAfterRootReplacement(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	parent := t.TempDir()
	dir := filepath.Join(parent, "workspace")
	writeHarnessFile(t, dir, ".zenloop/config.yaml", "model: {id: test}\ntools: [reload]\nskills: [conventions]\nsubagents: [reviewer]\ncompaction: {enabled: false}\n")
	writeCatalog := func(root, source string) {
		writeHarnessFile(t, root, ".zenloop/agents/reviewer.md", "---\nname: reviewer\ndescription: "+source+" reviewer\nsubagents: []\nskills: []\ntools: []\n---\n"+source+" guidance")
		writeHarnessFile(t, root, ".agents/skills/conventions/SKILL.md", "---\nname: conventions\ndescription: "+source+" conventions\n---\nBody")
	}
	writeCatalog(dir, "Initial")
	calls := 0
	m := harnessModel(func(_ context.Context, r model.Request) (model.Response, error) {
		calls++
		switch calls {
		case 1:
			return model.Response{StopReason: model.ToolCalls, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "refresh", Name: "reload", Arguments: json.RawMessage(`{}`)})}})}, nil
		case 2:
			var reviewerUpdated, skillUpdated bool
			for _, message := range r.Messages().All() {
				reviewerUpdated = reviewerUpdated || strings.Contains(message.Text(), `key="agents/definition/reviewer"`)
				skillUpdated = skillUpdated || strings.Contains(message.Text(), `key="skills/conventions"`)
			}
			var reviewerDescription string
			for _, definition := range r.Tools().All() {
				if definition.Name() == "spawn_agent" {
					reviewerDescription = definition.Description()
				}
			}
			if !reviewerUpdated || !skillUpdated || !strings.Contains(reviewerDescription, "Replacement reviewer") || strings.Contains(reviewerDescription, "Retained reviewer") {
				return model.Response{}, fmt.Errorf("refresh read another root: reviewer=%q, reviewerUpdated=%v, skillUpdated=%v", reviewerDescription, reviewerUpdated, skillUpdated)
			}
			results := 0
			for _, message := range r.Messages().All() {
				for _, result := range message.ToolResults().All() {
					var acknowledgment struct{ Status, Urgency string }
					err := result.Data().Decode(&acknowledgment)
					if !strings.HasPrefix(result.CallID(), "reload-") || result.Name() != "reload" || result.HasError() || err != nil || acknowledgment.Status != "queued" {
						return model.Response{}, fmt.Errorf("unexpected tool result: %+v", result)
					}
					results++
				}
			}
			if results != 1 {
				return model.Response{}, fmt.Errorf("got %d refresh results", results)
			}
			return model.Response{StopReason: model.Complete, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"})}, nil
		default:
			return model.Response{}, fmt.Errorf("unexpected request %d", calls)
		}
	})
	cfg := codeyaml.SessionConfig{WorkingDir: dir, Model: m, ResolveModel: func(context.Context, code.ModelDefinition) (model.Model, error) { return m, nil }}
	s, err := codeyaml.NewSession(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	moved := filepath.Join(parent, "moved")
	if err := os.Rename(dir, moved); err != nil {
		t.Fatal(err)
	}
	writeCatalog(moved, "Retained")
	writeHarnessFile(t, dir, ".zenloop/config.yaml", "model: {id: test}\ntools: [reload]\nskills: [conventions]\nsubagents: [reviewer]\ncompaction: {enabled: false}\n")
	writeCatalog(dir, "Replacement")
	err = s.Start("Refresh the available catalogs.")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	d := s.EffectiveDefinition()
	if calls != 2 || len(d.Subagents) != 1 || len(d.Skills) != 1 || d.Subagents[0].Parameters.SystemPrompt != "Replacement guidance" || d.Skills[0].Description != "Replacement conventions" {
		t.Fatalf("wrong retained catalog: calls=%d subagents=%+v skills=%+v", calls, d.Subagents, d.Skills)
	}
}
