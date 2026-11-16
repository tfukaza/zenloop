package yaml_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	codeyaml "github.com/tfukaza/zenloop/code/yaml"
	"github.com/tfukaza/zenloop/internal/tooltest"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

func refreshFixture(t *testing.T) (string, codeyaml.SessionConfig) {
	t.Helper()
	dir := t.TempDir()
	writeHarnessFile(t, dir, ".agent/config.yaml", "model: {id: test}\ncompaction: {enabled: false}\nsystem_prompt: KEEP ROOT\ntools: [read, refresh_catalogs]\nsubagents: [old]\nskills: [old-skill]\n")
	writeHarnessFile(t, dir, ".agent/subagent/old.md", "---\nname: old\ndescription: Old worker\ntools: [refresh_catalogs]\nsubagents: []\nskills: []\n---\nOld guidance")
	writeHarnessFile(t, dir, ".agent/subagent/new.md", "---\nname: new\ndescription: New worker\ntools: []\nsubagents: []\nskills: []\n---\nNew guidance")
	writeHarnessFile(t, dir, ".agent/skills/old-skill/SKILL.md", "---\nname: old-skill\ndescription: Old skill\n---\nOLD BODY")
	writeHarnessFile(t, dir, ".agent/skills/new-skill/SKILL.md", "---\nname: new-skill\ndescription: New skill\n---\nNEW BODY")
	m := harnessModel(func(context.Context, model.Request) (model.Response, error) {
		return model.Response{StopReason: model.Complete, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"})}, nil
	})
	compiled := &sdk.Agent{Name: "compiled", Description: "Host helper", Parameters: agentctx.AgentParameters{Model: m}}
	return dir, codeyaml.SessionConfig{WorkingDir: dir, Model: m, Subagents: []*sdk.Agent{compiled}, ResolveModel: func(context.Context, code.ModelDefinition) (model.Model, error) { return m, nil }}
}

// invokeRefresh reserves idle editing so assertions can observe admission before
// the real scheduler applies the update. It never waits inside the reservation.
func invokeRefresh(t *testing.T, s *sdk.Session, target *sdk.Session, cfg codeyaml.SessionConfig, args string) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	files, err := workspace.Open(s.WorkingDir())
	if err != nil {
		t.Fatal(err)
	}
	defer files.Close()
	bound := codeyaml.RefreshCatalogsTool(cfg).(sdk.AgentTool).BindAgent(target)
	registry, err := tool.NewRegistry([]tool.Tool{bound})
	if err != nil {
		t.Fatal(err)
	}
	var toolErr error
	err = target.EditContext(ctx, func(sdk.ContextEditContext) error {
		data, err := registry.Invoke(tool.Context{Context: ctx, Files: files}, model.NewToolCall(model.ToolCallInput{Name: "refresh_catalogs", Arguments: json.RawMessage(args)}))
		toolErr = err
		if err == nil && !strings.Contains(string(data), `"status":"queued"`) {
			return errors.New("refresh did not acknowledge admission")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	return toolErr
}

func TestRefreshCatalogSelectionsAreScopedAndPreserveHostDefinitions(t *testing.T) {
	for _, tc := range []struct {
		name, args       string
		children, skills []string
	}{
		{"replace both", `{"subagents":["new"],"skills":["new-skill"]}`, []string{"new", "compiled"}, []string{"new-skill"}},
		{"omit skills", `{"subagents":["new"]}`, []string{"new", "compiled"}, []string{"old-skill"}},
		{"omit agents", `{"skills":["new-skill"]}`, []string{"old", "compiled"}, []string{"new-skill"}},
		{"clear", `{"subagents":[],"skills":[]}`, []string{"compiled"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, cfg := refreshFixture(t)
			s, err := codeyaml.NewSession(t.Context(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Close(context.Background()) })
			before := s.EffectiveDefinition()
			if err := invokeRefresh(t, s, s, cfg, tc.args); err != nil {
				t.Fatal(err)
			}
			after := s.EffectiveDefinition()
			var children, skills []string
			for _, d := range after.Subagents {
				children = append(children, d.Name)
			}
			for _, d := range after.Skills {
				skills = append(skills, d.Name)
			}
			if !reflect.DeepEqual(children, tc.children) || !reflect.DeepEqual(skills, tc.skills) {
				t.Fatalf("children=%v skills=%v", children, skills)
			}
			if after.Parameters.SystemPrompt != before.Parameters.SystemPrompt || after.Parameters.MaxModelCalls != before.Parameters.MaxModelCalls || !reflect.DeepEqual(toolNames(after), toolNames(before)) {
				t.Fatal("catalog refresh changed unrelated configuration")
			}
			if after.Subagents[len(after.Subagents)-1].CatalogKey != "" {
				t.Fatal("compiled helper became catalog-owned")
			}
		})
	}
}

func TestRefreshValidationIsAtomic(t *testing.T) {
	for _, tc := range []struct {
		name, args string
		change     func(*testing.T, string)
	}{
		{name: "unknown skill", args: `{"subagents":["new"],"skills":["missing"]}`},
		{name: "unknown agent", args: `{"subagents":["missing"],"skills":["new-skill"]}`},
		{name: "compiled collision", args: `{"subagents":["compiled"],"skills":[]}`},
		{name: "duplicate", args: `{"skills":["new-skill","new-skill"]}`},
		{name: "null", args: `{"skills":null}`},
		{name: "no selection", args: `{}`},
		{name: "unknown argument", args: `{"skills":[],"path":"elsewhere"}`},
		{name: "bad urgency", args: `{"skills":[],"urgency":"soon"}`},
		{name: "malformed file", args: `{"subagents":["new"],"skills":[]}`, change: func(t *testing.T, dir string) {
			writeHarnessFile(t, dir, ".agent/subagent/new.md", "broken frontmatter")
		}},
		{name: "invalid referenced child", args: `{"subagents":["new"]}`, change: func(t *testing.T, dir string) {
			writeHarnessFile(t, dir, ".agent/subagent/new.md", "---\nname: new\ndescription: Broken\nsubagents: [missing]\n---\n")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, cfg := refreshFixture(t)
			var calls atomic.Int32
			cfg.Model = harnessModel(func(context.Context, model.Request) (model.Response, error) {
				calls.Add(1)
				return model.Response{}, errors.New("invalid refresh must not start a task")
			})
			s, err := codeyaml.NewSession(t.Context(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Close(context.Background()) })
			if tc.change != nil {
				tc.change(t, dir)
			}
			before := s.EffectiveDefinition()
			if err := invokeRefresh(t, s, s, cfg, tc.args); err == nil {
				t.Fatal("invalid refresh accepted")
			}
			after := s.EffectiveDefinition()
			if calls.Load() != 0 || s.History().Len() != 0 || !reflect.DeepEqual(after.Skills, before.Skills) || after.Subagents[0].CatalogKey != before.Subagents[0].CatalogKey {
				t.Fatal("failed refresh changed catalogs or emitted a success notice")
			}
		})
	}
}

func TestChildRefreshUsesItsOwnToolAndHonorsUrgency(t *testing.T) {
	for _, urgency := range []string{"", "normal", "urgent"} {
		t.Run("urgency="+urgency, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			_, cfg := refreshFixture(t)
			calls := 0
			lastChange := 3
			if urgency == "urgent" {
				lastChange = 2
			}
			childModel := harnessModel(func(_ context.Context, r model.Request) (model.Response, error) {
				calls++
				if calls == 1 {
					args := map[string]any{"subagents": []string{"new"}, "skills": []string{"new-skill"}}
					if urgency != "" {
						args["urgency"] = urgency
					}
					raw, _ := json.Marshal(args)
					return model.Response{StopReason: model.ToolCalls, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "refresh", Name: "refresh_catalogs", Arguments: raw})}})}, nil
				}
				notice := ""
				for _, message := range r.Messages().All() {
					if strings.Contains(message.Text(), "<catalog-update>") {
						notice += message.Text()
					}
				}
				wantChanged := calls >= lastChange
				if strings.Contains(r.SystemPrompt(), "New skill") != wantChanged {
					return model.Response{}, errors.New("child catalog applied at wrong boundary")
				}
				if (notice != "") != (calls == lastChange) {
					return model.Response{}, errors.New("child reminder timing is incorrect")
				}
				if !strings.Contains(r.SystemPrompt(), "Old guidance") {
					return model.Response{}, errors.New("child's own prompt changed")
				}
				return model.Response{StopReason: model.Complete, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"})}, nil
			})
			cfg.ResolveModel = func(context.Context, code.ModelDefinition) (model.Model, error) { return childModel, nil }
			s, err := codeyaml.NewSession(ctx, cfg)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Close(context.Background()) })
			children, err := s.Spawn(sdk.SpawnRequest{Name: "old", Instruction: "refresh"})
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Start("Summarize the child review."); err != nil {
				t.Fatal(err)
			}
			child := children[0]
			if _, err := s.Wait(ctx); err != nil {
				t.Fatal(err)
			}
			if err := s.WaitIdle(ctx); err != nil {
				t.Fatal(err)
			}
			if got := child.Subagents(); len(got) != 1 || got[0].Name != "new" {
				t.Fatalf("child catalog=%v", got)
			}
			if got := s.Subagents(); len(got) != 2 || got[0].Name != "old" {
				t.Fatalf("parent catalog=%v", got)
			}
			if s.EffectiveDefinition().Skills[0].Name != "old-skill" {
				t.Fatal("child changed its parent's skills")
			}
			err = child.Start("verify reminder expires")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := child.Wait(ctx); err != nil {
				t.Fatal(err)
			}
			if calls != lastChange+1 {
				t.Fatalf("child calls=%d", calls)
			}
		})
	}
}

func TestRepeatedRefreshDetectsSameNamePromptChanges(t *testing.T) {
	dir, cfg := refreshFixture(t)
	var notices []string
	cfg.Model = harnessModel(func(_ context.Context, r model.Request) (model.Response, error) {
		notice := ""
		for _, m := range r.Messages().All() {
			if strings.Contains(m.Text(), "<catalog-update>") {
				notice += m.Text()
			}
		}
		notices = append(notices, notice)
		return model.Response{StopReason: model.Complete, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"})}, nil
	})
	s, err := codeyaml.NewSession(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	children, err := s.Spawn(sdk.SpawnRequest{Name: "old", Instruction: "keep original"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Start("Summarize the child review."); err != nil {
		t.Fatal(err)
	}
	child := children[0]
	if _, err := s.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := s.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	notices = nil
	writeHarnessFile(t, dir, ".agent/subagent/old.md", "---\nname: old\ndescription: Old worker\ntools: [refresh_catalogs]\nsubagents: []\nskills: []\n---\nChanged guidance")
	for range 2 {
		if err := invokeRefresh(t, s, s, cfg, `{"subagents":["old"]}`); err != nil {
			t.Fatal(err)
		}
		err = s.Start("Inspect refreshed catalogs.")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = s.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if len(notices) != 2 || !strings.Contains(notices[0], `<subagent action="updated">old</subagent>`) || !strings.Contains(notices[1], "No catalog changes.") {
		t.Fatalf("notices=%v", notices)
	}
	if child.Parameters().SystemPrompt != "Old guidance" || s.EffectiveDefinition().Subagents[0].Parameters.SystemPrompt != "Changed guidance" {
		t.Fatal("refresh reconfigured an existing child or failed to refresh the recipe")
	}
}

func TestRefreshDoesNotDiscoverOmittedCatalogAndAllowsExternalFiles(t *testing.T) {
	dir, cfg := refreshFixture(t)
	s, err := codeyaml.NewSession(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	writeHarnessFile(t, dir, ".agent/subagent/new.md", "malformed and unrelated")
	if err := invokeRefresh(t, s, s, cfg, `{"skills":["new-skill"]}`); err != nil {
		t.Fatal(err)
	}
	outside := writeHarnessFile(t, t.TempDir(), "SKILL.md", "---\nname: new-skill\ndescription: Outside\n---\n")
	link := filepath.Join(dir, ".agent/skills/new-skill/SKILL.md")
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	if err := invokeRefresh(t, s, s, cfg, `{"skills":["new-skill"]}`); err != nil {
		t.Fatal(err)
	}
}

func TestRefreshToolIsOptionalAndForegroundOnly(t *testing.T) {
	_, cfg := refreshFixture(t)
	if _, err := tool.WithExecution(codeyaml.RefreshCatalogsTool(cfg), tool.ExecutionOptions{Mode: tool.BackgroundOnly}); err == nil {
		t.Fatal("refresh may not run in the background")
	}
	dir := t.TempDir()
	writeHarnessFile(t, dir, ".agent/config.yaml", "compaction: {enabled: false}\ntools: [read]\n")
	loaded, err := codeyaml.LoadSession(t.Context(), codeyaml.SessionConfig{WorkingDir: dir, Model: cfg.Model})
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Root.Capabilities.Tools["refresh_catalogs"] || !loaded.Root.Capabilities.Tools["read"] {
		t.Fatal("refresh was added without opting in")
	}
}

func TestSubagentOnlyRefreshSkipsUnreferencedSkills(t *testing.T) {
	dir, cfg := refreshFixture(t)
	s, err := codeyaml.NewSession(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	writeHarnessFile(t, dir, ".agent/skills/new-skill/SKILL.md", "broken and unrelated")
	if err := invokeRefresh(t, s, s, cfg, `{"subagents":["new"]}`); err != nil {
		t.Fatal(err)
	}
	if got := s.EffectiveDefinition().Skills; len(got) != 1 || got[0].Name != "old-skill" {
		t.Fatal("omitted skill selection changed")
	}
}

func TestQueuedRefreshRejectionIsReportedToTheModel(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	dir, cfg := refreshFixture(t)
	step := 0
	m := harnessModel(func(_ context.Context, r model.Request) (model.Response, error) {
		step++
		if step == 1 {
			return model.Response{StopReason: model.ToolCalls, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "refresh", Name: "refresh_catalogs", Arguments: json.RawMessage(`{"skills":["new-skill"],"urgency":"urgent"}`)})}})}, nil
		}
		var failed bool
		for _, message := range r.Messages().All() {
			if strings.Contains(message.Text(), "<catalog-update>") {
				return model.Response{}, errors.New("failed application emitted a success reminder")
			}
			failed = failed || strings.Contains(message.Text(), "<configuration-update-error>")
		}
		if failed != (step == 2) || strings.Contains(r.SystemPrompt(), "New skill") {
			return model.Response{}, errors.New("missing transient rejection or failed update changed catalog")
		}
		return model.Response{StopReason: model.Complete, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "handled"})}, nil
	})
	conflict := tooltest.Fixture{Spec: tool.Definition{Name: "load_skill", Description: "Host-owned tool", Parameters: map[string]any{"type": "object"}, OutputSchema: tool.TextSchema()}}
	s, err := sdk.NewSession(ctx, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}, Tools: []tool.Tool{codeyaml.RefreshCatalogsTool(cfg), conflict}}, sdk.SessionConfig{WorkingDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	for _, message := range []string{"attempt refresh", "follow up"} {
		err = s.Start(message)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Wait(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if step != 3 || len(s.EffectiveDefinition().Skills) != 0 {
		t.Fatal("failed refresh did not leave the original catalog usable")
	}
	for _, message := range s.History().All() {
		if strings.Contains(message.Text(), "<configuration-update-error>") {
			t.Fatal("request-only error entered retained history")
		}
	}
}

func TestRefreshPreservesDisabledCompiledSubagent(t *testing.T) {
	_, cfg := refreshFixture(t)
	s, err := codeyaml.NewSession(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(context.Background())
	operation, err := s.Update(t.Context(), sdk.AgentUpdate{Capabilities: sdk.CapabilityUpdate{Subagents: map[string]bool{"compiled": false}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = operation.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := invokeRefresh(t, s, s, cfg, `{"subagents":["new"]}`); err != nil {
		t.Fatal(err)
	}
	if s.Capabilities().Subagents["compiled"] {
		t.Fatal("file refresh re-enabled compiled helper")
	}
}
