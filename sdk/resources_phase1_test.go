package sdk_test

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/tfukaza/zenloop/sdk/work"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/builtin"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"
)

func phase1Session(t *testing.T, dir string, a *sdk.Agent) *sdk.Session {
	t.Helper()
	s, err := sdk.NewSession(t.Context(), a, sdk.SessionConfig{WorkingDir: dir, DocsRoot: ".zenloop/docs"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return s
}
func phase1File(t *testing.T, dir, name, body string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}
func phase1ReadModel() model.Model {
	return modelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		last := r.Messages().At(r.Messages().Len() - 1)
		for i := r.Messages().Len() - 1; i >= 0; i-- {
			candidate := r.Messages().At(i)
			if candidate.ToolResults().Len() > 0 || strings.HasPrefix(candidate.Text(), "docs://") || strings.HasPrefix(candidate.Text(), "skills://") {
				last = candidate
				break
			}
		}
		results := last.ToolResults()
		if results.Len() > 0 {
			if results.At(0).HasError() {
				return completion("READ_ERROR"), nil
			}
			return completion(results.At(0).Data().String()), nil
		}
		if !strings.HasPrefix(last.Text(), "docs://") && !strings.HasPrefix(last.Text(), "skills://") {
			return completion("ack"), nil
		}
		args, _ := json.Marshal(map[string]string{"path": last.Text()})
		return batch(model.NewToolCall(model.ToolCallInput{ID: "read-doc", Name: "read", Arguments: args})), nil
	})
}
func phase1Read(t *testing.T, s *sdk.Session, path string) string {
	t.Helper()
	if err := s.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := s.Start(path); err != nil {
		t.Fatal(err)
	}
	result, err := s.Wait(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return result.Text
}

func TestPhase1DispatcherRequiresExplicitSelectionAndCompiledScripts(t *testing.T) {
	script := tooltest.Fixture{Spec: spec("compiled_script"), Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) { return tool.Text("ok"), nil }}
	for _, tc := range []struct {
		name             string
		scripts          []tool.Tool
		selectDispatcher bool
		want             bool
	}{
		{"compiled scripts alone", []tool.Tool{script}, false, false},
		{"compiled instructions only", nil, true, false},
		{"explicit compiled dispatcher", []tool.Tool{script}, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := modelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
				found := false
				for _, d := range r.Tools().All() {
					found = found || d.Name() == "run_skill_script"
				}
				if found != tc.want {
					t.Errorf("dispatcher advertised=%v want=%v", found, tc.want)
				}
				return completion("done"), nil
			})
			a := &sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}, Skills: []skill.Definition{{Name: "compiled", Description: "Compiled skill", Instructions: "Do work", Scripts: tc.scripts}}}
			if tc.selectDispatcher {
				a.Tools = []tool.Tool{sdk.RunSkillScriptTool()}
			}
			s := phase1Session(t, t.TempDir(), a)
			if err := s.Start("go"); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Wait(t.Context()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestPhase1CompiledScriptUsesOuterCallAndBusinessArguments(t *testing.T) {
	var executed atomic.Int32
	var executionCallID string
	script := tooltest.Fixture{Spec: tool.Definition{Name: "echo", Description: "Echo value", Parameters: map[string]any{"type": "object", "properties": map[string]any{"value": map[string]any{"type": "integer"}}, "required": []any{"value"}, "additionalProperties": false}, OutputSchema: map[string]any{"type": "object"}}, Fn: func(c tool.Context, args json.RawMessage) (json.RawMessage, error) {
		executed.Add(1)
		executionCallID = c.CallID
		if c.CallID == "" {
			t.Error("missing invocation identity")
		}
		if string(args) != `{"value":7}` {
			t.Errorf("business args=%s", args)
		}
		return args, nil
	}}
	calls := 0
	m := modelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		calls++
		switch calls {
		case 1:
			return batch(model.NewToolCall(model.ToolCallInput{ID: "outer-call", Name: "run_skill_script", Arguments: json.RawMessage(`{"skill":"compiled","script":"echo","arguments":{"value":7}}`)})), nil
		case 2:
			result := r.Messages().At(r.Messages().Len() - 1).ToolResults().At(0)
			if result.CallID() != executionCallID {
				t.Errorf("result identity does not match execution: %q vs %q", result.CallID(), executionCallID)
			}
			if result.HasError() || result.Data().String() != `{"value":7}` {
				t.Errorf("script result=%+v", result)
			}
			return completion("done"), nil
		default:
			t.Error("unexpected inference")
			return completion("unexpected"), nil
		}
	})
	s := phase1Session(t, t.TempDir(), &sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}, Tools: []tool.Tool{sdk.RunSkillScriptTool()}, Skills: []skill.Definition{{Name: "compiled", Description: "Compiled", Instructions: "Execute echo", Scripts: []tool.Tool{script}}}})
	if err := s.Start("go"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if calls != 2 || executed.Load() != 1 {
		t.Fatalf("model=%d scripts=%d", calls, executed.Load())
	}
}

func TestPhase1DocsReloadIsPerAgentAndFileContentsStayLive(t *testing.T) {
	dir := t.TempDir()
	phase1File(t, dir, ".zenloop/docs/old.md", "ORIGINAL")
	m := phase1ReadModel()
	childRecipe := &sdk.Agent{Name: "child", Description: "Child", Parameters: agentctx.AgentParameters{Model: m}, Tools: []tool.Tool{builtin.ReadFile{}}}
	root := phase1Session(t, dir, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}, Tools: []tool.Tool{builtin.ReadFile{}}, Subagents: []*sdk.Agent{childRecipe}})
	child, task, err := sdk.SpawnForTest(root, "child", "docs://old.md", sdk.SpawnOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := task.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := root.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	phase1File(t, dir, ".zenloop/docs/old.md", "EDITED")
	phase1File(t, dir, ".zenloop/docs/new.md", "NEW_DOCUMENT")
	for _, s := range []*sdk.Session{root, child} {
		if got := phase1Read(t, s, "docs://old.md"); !strings.Contains(got, "EDITED") {
			t.Fatalf("live bytes: %q", got)
		}
		if got := phase1Read(t, s, "docs://new.md"); got != "READ_ERROR" {
			t.Fatalf("new membership exposed before reload: %q", got)
		}
	}
	op, err := child.ReloadDocs(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := op.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := phase1Read(t, child, "docs://new.md"); !strings.Contains(got, "NEW_DOCUMENT") {
		t.Fatalf("child reload: %q", got)
	}
	if got := phase1Read(t, root, "docs://new.md"); got != "READ_ERROR" {
		t.Fatalf("child reload changed root: %q", got)
	}
}

func TestPhase1FullReloadFailurePreservesSettingsAndCatalog(t *testing.T) {
	dir := t.TempDir()
	phase1File(t, dir, ".zenloop/docs/disk.md", "ORIGINAL")
	var callbackCalls atomic.Int32
	s := phase1Session(t, dir, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: phase1ReadModel(), SystemPrompt: "OLD_PROMPT"}, Tools: []tool.Tool{builtin.ReadFile{}}, Callbacks: sdk.AgentCallbacks{ReloadConfig: func(_ context.Context, snapshot *sdk.Agent) (sdk.AgentUpdate, error) {
		callbackCalls.Add(1)
		snapshot.Parameters.SystemPrompt = "MUTATED_SNAPSHOT"
		prompt := "NEW_PROMPT"
		var docs fs.FS = fstest.MapFS{"disk.md": &fstest.MapFile{Data: []byte("CONFLICT")}}
		return sdk.AgentUpdate{Parameters: sdk.AgentParametersUpdate{SystemPrompt: &prompt}, Docs: &docs}, nil
	}}})
	op, err := s.Reload(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := op.Wait(t.Context()); err == nil {
		t.Fatal("conflicting docs reload succeeded")
	}
	if callbackCalls.Load() != 1 || s.Parameters().SystemPrompt != "OLD_PROMPT" {
		t.Fatalf("reload partially applied: calls=%d prompt=%q", callbackCalls.Load(), s.Parameters().SystemPrompt)
	}
	if got := phase1Read(t, s, "docs://disk.md"); !strings.Contains(got, "ORIGINAL") {
		t.Fatalf("old catalog lost: %q", got)
	}
}

func TestPhase1CompiledBackgroundScriptSharesWaitCancelAndHookIdentity(t *testing.T) {
	for _, cancelWork := range []bool{false, true} {
		t.Run(map[bool]string{false: "wait", true: "cancel"}[cancelWork], func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			entered, release := make(chan struct{}), make(chan struct{})
			var before, after atomic.Int32
			var businessCallID string
			script := tooltest.Fixture{Spec: tool.Definition{Name: "echo", Description: "Echo value", Parameters: map[string]any{"type": "object", "properties": map[string]any{"value": map[string]any{"type": "integer"}}, "required": []any{"value"}, "additionalProperties": false}, OutputSchema: map[string]any{"type": "object"}}, Fn: func(c tool.Context, args json.RawMessage) (json.RawMessage, error) {
				businessCallID = c.CallID
				if string(args) != `{"value":7}` {
					t.Errorf("business arguments=%s", args)
				}
				close(entered)
				select {
				case <-release:
					return args, nil
				case <-c.Done():
					return nil, c.Err()
				}
			}}
			wrapped, err := tool.WithExecution(script, tool.ExecutionOptions{Mode: tool.ModelChoice})
			if err != nil {
				t.Fatal(err)
			}
			checkHook := func(c sdk.ToolCallContext) {
				t.Helper()
				if c.ToolName != "run_skill_script" {
					return
				}
				var envelope struct {
					Skill, Script string
					Arguments     struct {
						Value      int
						Background bool
					}
				}
				if err := json.Unmarshal(c.Arguments, &envelope); err != nil || envelope.Skill != "compiled" || envelope.Script != "echo" || envelope.Arguments.Value != 7 || !envelope.Arguments.Background {
					t.Errorf("hook lost compiled invocation: %s %v", c.Arguments, err)
				}
				if c.CallID == "" || c.WorkID != c.CallID {
					t.Errorf("hook work/call identity: %+v", c)
				}
			}
			rounds := 0
			workID := ""
			m := modelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
				rounds++
				if rounds == 1 {
					return batch(model.NewToolCall(model.ToolCallInput{ID: "launch", Name: "run_skill_script", Arguments: json.RawMessage(`{"skill":"compiled","script":"echo","arguments":{"value":7,"background":true}}`)})), nil
				}
				if rounds == 2 {
					select {
					case <-entered:
					case <-ctx.Done():
						return model.Response{}, ctx.Err()
					}
					for _, msg := range r.Messages().All() {
						for _, result := range msg.ToolResults().All() {
							if result.Name() == "run_skill_script" {
								if result.HasError() {
									return model.Response{}, fmt.Errorf("background admission failed: %+v", result)
								}
								workID = result.CallID()
							}
						}
					}
					if workID == "" {
						return model.Response{}, fmt.Errorf("background admission missing")
					}
					if workID != businessCallID {
						t.Errorf("admission identity=%q execution=%q", workID, businessCallID)
					}
					if cancelWork {
						raw, _ := json.Marshal(map[string]string{"id": workID})
						return batch(model.NewToolCall(model.ToolCallInput{ID: "cancel", Name: "cancel_background", Arguments: raw})), nil
					}
					close(release)
				}
				if rounds == 2 || cancelWork && rounds == 3 {
					raw, _ := json.Marshal(map[string]string{"tool_run_id": workID})
					return batch(model.NewToolCall(model.ToolCallInput{ID: "wait", Name: "wait_tool", Arguments: raw})), nil
				}
				for _, msg := range r.Messages().All() {
					for _, result := range msg.ToolResults().All() {
						if result.Name() == "wait_tool" && result.HasError() {
							t.Errorf("wait tool rejected compiled work: %+v", result)
						}
					}
				}
				return completion("done"), nil
			})
			s := phase1Session(t, t.TempDir(), &sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}, Tools: []tool.Tool{sdk.RunSkillScriptTool(), builtin.WaitTool{}, builtin.CancelBackground{}}, Skills: []skill.Definition{{Name: "compiled", Description: "Compiled", Instructions: "Run echo", Scripts: []tool.Tool{wrapped}}}, Callbacks: sdk.AgentCallbacks{BeforeTool: []sdk.BeforeToolCallback{func(c sdk.ToolCallContext) error {
				if c.ToolName == "run_skill_script" {
					before.Add(1)
					checkHook(c)
				}
				return nil
			}}, AfterTool: []sdk.AfterToolCallback{func(c sdk.ToolResultContext) {
				if c.ToolName == "run_skill_script" {
					after.Add(1)
					checkHook(c.ToolCallContext)
				}
			}}}})
			if err := s.Start("go"); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Wait(ctx); err != nil {
				t.Fatal(err)
			}
			if err := s.WaitIdle(ctx); err != nil {
				t.Fatal(err)
			}
			if before.Load() != 1 || after.Load() != 1 {
				t.Fatalf("script hooks: before=%d after=%d", before.Load(), after.Load())
			}
			handle, ok := s.Work(workID)
			if !ok {
				t.Fatal("compiled work not retained")
			}
			want := work.Completed
			if cancelWork {
				want = work.Canceled
			}
			if got := handle.Snapshot().Status; got != want {
				t.Fatalf("work status=%s want=%s", got, want)
			}
		})
	}
}

func TestSkillRefreshRemountsOnlyAssignedResourcesForInvokingAgent(t *testing.T) {
	dir := t.TempDir()
	const path = ".agents/skills/disk/SKILL.md"
	phase1File(t, dir, path, "---\nname: disk\ndescription: Disk\n---\nDisk body")
	skills := []skill.Definition{
		{Name: "disk", Description: "Disk", Path: path},
		{Name: "compiled", Description: "Compiled", Instructions: "Compiled instructions"},
	}
	reader := phase1ReadModel()
	childRecipe := &sdk.Agent{Name: "child", Description: "Child", Parameters: agentctx.AgentParameters{Model: reader}, Tools: []tool.Tool{builtin.ReadFile{}}, Skills: skills}
	root := phase1Session(t, dir, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: reader}, Subagents: []*sdk.Agent{childRecipe}})
	first, firstTask, err := sdk.SpawnForTest(root, "child", "first", sdk.SpawnOptions{})
	if err != nil {
		t.Fatal(err)
	}
	second, secondTask, err := sdk.SpawnForTest(root, "child", "second", sdk.SpawnOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, task := range []*sdk.Task{firstTask, secondTask} {
		if _, err := task.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
	}

	phase1File(t, dir, ".agents/skills/disk/reference.md", "New reference")
	phase1File(t, dir, ".agents/skills/unassigned/SKILL.md", "malformed")
	for _, child := range []*sdk.Session{first, second} {
		if got := phase1Read(t, child, "skills://disk"); strings.Contains(got, "reference.md") {
			t.Fatalf("new reference appeared without refresh: %s", got)
		}
	}
	h, err := first.ReloadSkills(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := phase1Read(t, first, "skills://disk"); !strings.Contains(got, "reference.md") {
		t.Fatalf("assigned resource index did not refresh: %s", got)
	}
	if got := phase1Read(t, second, "skills://disk"); strings.Contains(got, "reference.md") {
		t.Fatalf("refresh changed sibling's index: %s", got)
	}
	if got := phase1Read(t, first, "skills://"); !strings.Contains(got, "compiled") || strings.Contains(got, "unassigned") {
		t.Fatalf("refresh changed skill assignments: %s", got)
	}
}

func TestPhase1ReloadWaitsForToolBatchAndKeepsInFlightScriptBinding(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	entered, queued, release, callback := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	script := func(text string, hold bool) tool.Tool {
		return tooltest.Fixture{Spec: spec("execute"), Fn: func(c tool.Context, _ json.RawMessage) (json.RawMessage, error) {
			if hold {
				close(entered)
				select {
				case <-release:
				case <-c.Done():
					return nil, c.Err()
				}
			}
			return tool.Text(text), nil
		}}
	}
	definition := func(implementation tool.Tool) skill.Definition {
		return skill.Definition{Name: "compiled", Description: "Compiled", Instructions: "Execute", Scripts: []tool.Tool{implementation}}
	}
	old, newScript := definition(script("OLD", true)), definition(script("NEW", false))
	rounds := 0
	invoke := func(id string) model.ToolCall {
		return model.NewToolCall(model.ToolCallInput{ID: id, Name: "run_skill_script", Arguments: json.RawMessage(`{"skill":"compiled","script":"execute","arguments":{}}`)})
	}
	m := modelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		rounds++
		switch rounds {
		case 1:
			return batch(invoke("old"), model.NewToolCall(model.ToolCallInput{ID: "reload", Name: "reload", Arguments: json.RawMessage(`{}`)})), nil
		case 2:
			found := false
			for _, msg := range r.Messages().All() {
				for _, result := range msg.ToolResults().All() {
					if result.Name() == "run_skill_script" {
						found = true
						if result.HasError() || resultText(result) != "OLD" {
							t.Errorf("in-flight script binding changed: %+v", result)
						}
					}
				}
			}
			if !found {
				t.Error("missing old script result")
			}
			return batch(invoke("new")), nil
		case 3:
			results := r.Messages().At(r.Messages().Len() - 1).ToolResults()
			if results.Len() != 1 || results.At(0).HasError() || resultText(results.At(0)) != "NEW" {
				t.Errorf("reloaded script not used: %+v", results)
			}
			return completion("done"), nil
		default:
			return model.Response{}, fmt.Errorf("unexpected inference %d", rounds)
		}
	})
	s := phase1Session(t, t.TempDir(), &sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}, Tools: []tool.Tool{sdk.RunSkillScriptTool(), sdk.ReloadTool()}, Skills: []skill.Definition{old}, Callbacks: sdk.AgentCallbacks{ReloadConfig: func(context.Context, *sdk.Agent) (sdk.AgentUpdate, error) {
		close(callback)
		skills := []skill.Definition{newScript}
		return sdk.AgentUpdate{Skills: &skills}, nil
	}, AfterTool: []sdk.AfterToolCallback{func(c sdk.ToolResultContext) {
		if c.ToolName == "reload" {
			close(queued)
		}
	}}}})
	if err := s.Start("go"); err != nil {
		t.Fatal(err)
	}
	for _, signal := range []<-chan struct{}{entered, queued} {
		select {
		case <-signal:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	select {
	case <-callback:
		t.Error("reload callback ran during unfinished tool batch")
	default:
	}
	close(release)
	if _, err := s.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-callback:
	default:
		t.Error("queued reload never invoked callback")
	}
}

func TestPhase1SkillsReloadPreservesDisabledAndDeniedCatalogEntries(t *testing.T) {
	for _, ceiling := range []bool{false, true} {
		t.Run(map[bool]string{false: "agent policy", true: "session ceiling"}[ceiling], func(t *testing.T) {
			dir := t.TempDir()
			for _, name := range []string{"allowed", "disabled", "denied"} {
				phase1File(t, dir, ".agents/skills/"+name+"/SKILL.md", "---\nname: "+name+"\ndescription: Test skill\n---\nPRIVATE "+name)
			}
			policy := sdk.CapabilityPolicy{Skills: sdk.NameRules{Deny: []string{"denied", "new-denied"}}}
			skills := []skill.Definition{
				{Name: "allowed", Description: "Allowed", Path: ".agents/skills/allowed/SKILL.md"},
				{Name: "disabled", Description: "Disabled", Path: ".agents/skills/disabled/SKILL.md"},
				{Name: "denied", Description: "Denied", Path: ".agents/skills/denied/SKILL.md"},
			}
			a := &sdk.Agent{Parameters: agentctx.AgentParameters{Model: phase1ReadModel()}, Skills: skills, Tools: []tool.Tool{builtin.ReadFile{}}, Capabilities: sdk.CapabilityUpdate{Skills: map[string]bool{"disabled": false}}}
			cfg := sdk.SessionConfig{WorkingDir: dir, DocsRoot: ".zenloop/docs"}
			if ceiling {
				cfg.Policy = policy
			} else {
				a.Policy = policy
			}
			s, err := sdk.NewSession(t.Context(), a, cfg)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Close(context.Background()) })
			for _, name := range []string{"new-allowed", "new-denied"} {
				phase1File(t, dir, ".agents/skills/"+name+"/SKILL.md", "---\nname: "+name+"\ndescription: New skill\n---\nPRIVATE "+name)
			}
			h, err := s.ReloadSkills(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := h.Wait(t.Context()); err != nil {
				t.Fatal(err)
			}
			selected := s.Capabilities().Skills
			for _, name := range []string{"disabled", "denied"} {
				if enabled, known := selected[name]; !known || enabled {
					t.Fatalf("disabled registration lost or enabled: %q %+v", name, selected)
				}
			}
			if !selected["allowed"] || selected["new-allowed"] || selected["new-denied"] {
				t.Fatalf("refresh changed assignment: %+v", selected)
			}
			if len(s.Definition().Skills) != 3 || len(s.EffectiveDefinition().Skills) != 1 {
				t.Fatalf("catalog/selection mismatch: registered=%d effective=%d", len(s.Definition().Skills), len(s.EffectiveDefinition().Skills))
			}
			for _, name := range []string{"disabled", "denied", "new-allowed", "new-denied"} {
				if got := phase1Read(t, s, "skills://"+name+"/SKILL.md"); got != "READ_ERROR" {
					t.Fatalf("disabled namespace exposed %q: %q", name, got)
				}
			}
			h, err = s.Update(t.Context(), sdk.AgentUpdate{Capabilities: sdk.CapabilityUpdate{Skills: map[string]bool{"denied": true}}})
			if err == nil {
				_, err = h.Wait(t.Context())
			}
			if err == nil {
				t.Fatal("denied capability re-enabled")
			}
			replacements := s.Definition().Skills
			h, err = s.Update(t.Context(), sdk.AgentUpdate{Skills: &replacements, Capabilities: sdk.CapabilityUpdate{Skills: map[string]bool{"denied": true, "disabled": false}}})
			if err == nil {
				_, err = h.Wait(t.Context())
			}
			if err == nil {
				t.Fatal("replacement catalog bypassed denied capability")
			}
			if s.Capabilities().Skills["denied"] || !s.Capabilities().Skills["allowed"] {
				t.Fatal("failed enable changed selection")
			}
		})
	}
}

func TestChildCanDisableAssignedSkillOrLoader(t *testing.T) {
	for _, disableSkill := range []bool{true, false} {
		t.Run(map[bool]string{true: "skill disabled", false: "loader disabled"}[disableSkill], func(t *testing.T) {
			dir := t.TempDir()
			phase1File(t, dir, ".agents/skills/disk/SKILL.md", "---\nname: disk\ndescription: Disk skill\n---\nPRIVATE DISK BODY")
			reader := phase1ReadModel()
			childModel := modelFunc(func(ctx context.Context, r model.Request) (model.Response, error) {
				for _, definition := range r.Tools().All() {
					if definition.Name() == "load_skill" {
						t.Error("disabled child loader exposed")
					}
				}
				if strings.Contains(r.SystemPrompt(), "load_skill") {
					t.Error("prompt suggested the disabled loader")
				}
				return reader.Generate(ctx, r)
			})
			disk := skill.Definition{Name: "disk", Description: "Disk", Path: ".agents/skills/disk/SKILL.md"}
			childRecipe := &sdk.Agent{Name: "child", Description: "Child", Parameters: agentctx.AgentParameters{Model: childModel}, Tools: []tool.Tool{builtin.ReadFile{}}, Skills: []skill.Definition{disk}}
			if disableSkill {
				childRecipe.Capabilities.Skills = map[string]bool{"disk": false}
			} else {
				childRecipe.Capabilities.Tools = map[string]bool{"load_skill": false}
			}
			root := phase1Session(t, dir, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: reader}, Skills: []skill.Definition{disk}, Subagents: []*sdk.Agent{childRecipe}})
			child, task, err := sdk.SpawnForTest(root, "child", "skills://disk/SKILL.md", sdk.SpawnOptions{})
			if err != nil {
				t.Fatal(err)
			}
			result, err := task.Wait(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if disableSkill {
				if result.Text != "READ_ERROR" {
					t.Fatalf("disabled child skill accessible directly: %q", result.Text)
				}
			} else {
				if !strings.Contains(result.Text, "PRIVATE DISK BODY") {
					t.Fatalf("disabling loader also disabled permitted resource: %q", result.Text)
				}
			}
			if !disableSkill && child.Capabilities().Tools["load_skill"] {
				t.Fatal("child loader selection enabled")
			}
			if !root.Capabilities().Skills["disk"] || !root.Capabilities().Tools["load_skill"] {
				t.Fatal("child selection changed parent")
			}
		})
	}
}

func TestPhase1UpdatedChildHasNoImplicitSkill(t *testing.T) {
	testNewChildHasNoImplicitSkill(t, false)
}
func TestPhase1ReloadCallbackChildHasNoImplicitSkill(t *testing.T) {
	testNewChildHasNoImplicitSkill(t, true)
}
func testNewChildHasNoImplicitSkill(t *testing.T, reload bool) {
	dir := t.TempDir()
	phase1File(t, dir, ".agents/skills/disk/SKILL.md", "---\nname: disk\ndescription: Disk skill\n---\nPRIVATE DISK BODY")
	reader := phase1ReadModel()
	childModel := modelFunc(func(ctx context.Context, r model.Request) (model.Response, error) {
		for _, definition := range r.Tools().All() {
			if definition.Name() == "load_skill" {
				t.Error("updated child exposed disabled skill loader")
			}
		}
		return reader.Generate(ctx, r)
	})
	var children []*sdk.Agent
	rootRecipe := &sdk.Agent{Parameters: agentctx.AgentParameters{Model: reader}}
	if reload {
		rootRecipe.Callbacks.ReloadConfig = func(context.Context, *sdk.Agent) (sdk.AgentUpdate, error) {
			return sdk.AgentUpdate{Subagents: &children}, nil
		}
	}
	root := phase1Session(t, dir, rootRecipe)
	childRecipe := &sdk.Agent{Name: "child", Description: "Dynamically added child", Parameters: agentctx.AgentParameters{Model: childModel}, Tools: []tool.Tool{builtin.ReadFile{}}}
	children = []*sdk.Agent{childRecipe}
	var h *sdk.OperationHandle
	var err error
	if reload {
		h, err = root.Reload(t.Context())
	} else {
		h, err = root.Update(t.Context(), sdk.AgentUpdate{Subagents: &children})
	}
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := root.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(childRecipe.Skills) != 0 {
		t.Fatal("discovery mutated caller-owned child recipe")
	}
	child, task, err := sdk.SpawnForTest(root, "child", "skills://disk/SKILL.md", sdk.SpawnOptions{})
	if err != nil {
		t.Fatal(err)
	}
	result, err := task.Wait(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if result.Text != "READ_ERROR" {
		t.Fatalf("updated child accessed disabled disk skill: %q", result.Text)
	}
	if _, known := child.Capabilities().Skills["disk"]; known {
		t.Fatalf("updated child selection: %+v", child.Capabilities().Skills)
	}
	if _, known := root.Capabilities().Skills["disk"]; known {
		t.Fatal("root unexpectedly registered disk skill")
	}
}

func TestSDKReadsOnlySuppliedResourceCatalogs(t *testing.T) {
	dir := t.TempDir()
	phase1File(t, dir, ".agents/skills/sentinel/SKILL.md", "---\nname: sentinel\ndescription: Sentinel\n---\nhidden")
	phase1File(t, dir, ".zenloop/docs/sentinel.md", "hidden")

	loaded, err := skill.Load(fstest.MapFS{
		"SKILL.md": &fstest.MapFile{Data: []byte("---\nname: supplied\ndescription: Supplied skill\n---\nvisible skill")},
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, workingDir := range map[string]string{"workspace": dir, "workspace-free": ""} {
		t.Run(name, func(t *testing.T) {
			session, err := sdk.NewSession(t.Context(), &sdk.Agent{
				Parameters: agentctx.AgentParameters{Model: phase1ReadModel()},
				Tools:      []tool.Tool{builtin.ReadFile{}},
				Skills:     []skill.Definition{loaded},
				Docs:       fstest.MapFS{"supplied.md": &fstest.MapFile{Data: []byte("visible docs")}},
			}, sdk.SessionConfig{WorkingDir: workingDir})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := session.Close(context.Background()); err != nil {
					t.Error(err)
				}
			})
			for path, want := range map[string]string{
				"skills://supplied/SKILL.md": "visible skill",
				"docs://supplied.md":         "visible docs",
				"skills://sentinel/SKILL.md": "READ_ERROR",
				"docs://sentinel.md":         "READ_ERROR",
			} {
				if got := phase1Read(t, session, path); !strings.Contains(got, want) {
					t.Errorf("%s: got %q, want %q", path, got, want)
				}
			}
		})
	}
}

func TestSkillAssignmentsScopeURIsLoaderAndCompiledScripts(t *testing.T) {
	dir := t.TempDir()
	const diskPath = ".agents/skills/disk/SKILL.md"
	phase1File(t, dir, diskPath, "---\nname: disk\ndescription: Disk skill\n---\nshared-marker")
	reads, err := tool.NewRegistry([]tool.Tool{builtin.ReadFile{}})
	if err != nil {
		t.Fatal(err)
	}
	bridgeSpec := (builtin.ReadFile{}).Definition()
	bridgeSpec.Name = "bridge_read"
	bridge := tooltest.Fixture{Spec: bridgeSpec, Fn: func(c tool.Context, args json.RawMessage) (json.RawMessage, error) {
		out, err := c.InvokeTool(c.Context, reads, model.NewToolCall(model.ToolCallInput{ID: "bridged-read", Name: "read", Arguments: args}))
		return out.Data, err
	}}
	var scriptCalls atomic.Int32
	scriptSpec := spec("check")
	scriptSpec.OutputSchema = map[string]any{"type": "object", "properties": map[string]any{"result": map[string]any{"type": "string"}}}
	script := tooltest.Fixture{Spec: scriptSpec, Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) {
		scriptCalls.Add(1)
		return json.RawMessage(`{"result":"script-ran"}`), nil
	}}
	compiled := func(name string) skill.Definition {
		return skill.Definition{Name: name, Description: name + " description", Instructions: "shared-marker", Scripts: []tool.Tool{script}}
	}
	probe := func(allowed, foreign string, scripts bool) model.Model {
		call := func(id, name, args string) model.ToolCall {
			return model.NewToolCall(model.ToolCallInput{ID: id, Name: name, Arguments: json.RawMessage(args)})
		}
		return modelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
			results := r.Messages().At(r.Messages().Len() - 1).ToolResults()
			if results.Len() == 0 {
				if strings.Contains(r.SystemPrompt(), foreign+" description") || strings.Contains(r.SystemPrompt(), "shared-marker") {
					return model.Response{}, fmt.Errorf("prompt disclosed skill metadata or instructions")
				}
				if scripts && !strings.Contains(r.SystemPrompt(), allowed+" description") {
					return model.Response{}, fmt.Errorf("assigned compiled skill missing from prompt")
				}
				uri := "skills://" + allowed + "/SKILL.md"
				calls := []model.ToolCall{
					call("glob", "glob", `{"path":"skills://","pattern":"**/SKILL.md"}`),
					call("search", "search", `{"path":"skills://","pattern":"shared-marker"}`),
					call("read", "read", `{"path":"skills://"}`),
					call("bridge", "bridge_read", fmt.Sprintf(`{"path":%q}`, uri)),
					call("bridge-foreign", "bridge_read", fmt.Sprintf(`{"path":"skills://%s/SKILL.md"}`, foreign)),
					call("load", "load_skill", fmt.Sprintf(`{"name":%q}`, allowed)),
					call("foreign", "load_skill", fmt.Sprintf(`{"name":%q}`, foreign)),
					call("unknown", "load_skill", `{"name":"unknown"}`),
				}
				if scripts {
					calls = append(calls,
						call("script", "run_skill_script", fmt.Sprintf(`{"skill":%q,"script":"check","arguments":{}}`, allowed)),
						call("script-foreign", "run_skill_script", fmt.Sprintf(`{"skill":%q,"script":"check","arguments":{}}`, foreign)),
					)
				}
				return batch(calls...), nil
			}
			ids := []string{"glob", "search", "read", "bridge", "bridge-foreign", "load", "foreign", "unknown"}
			if scripts {
				ids = append(ids, "script", "script-foreign")
			}
			if results.Len() != len(ids) {
				return model.Response{}, fmt.Errorf("got %d results for %d tool calls", results.Len(), len(ids))
			}
			for i, result := range results.All() {
				id, data := ids[i], result.Data().String()
				switch id {
				case "glob", "read", "search":
					if result.HasError() || !strings.Contains(data, allowed) || strings.Contains(data, foreign) {
						return model.Response{}, fmt.Errorf("%s returned %s, error %v", id, data, result.Error())
					}
				case "load", "bridge":
					if result.HasError() || !strings.Contains(data, "shared-marker") {
						return model.Response{}, fmt.Errorf("%s did not return assigned instructions: %s (%v)", id, data, result.Error())
					}
				case "foreign", "unknown":
					name := foreign
					if id == "unknown" {
						name = "unknown"
					}
					if !result.HasError() || result.Error().Message != fmt.Sprintf("unknown skill %q", name) {
						return model.Response{}, fmt.Errorf("%s did not report unknown skill: %v", id, result.Error())
					}
				case "bridge-foreign", "script-foreign":
					if !result.HasError() {
						return model.Response{}, fmt.Errorf("%s exposed the unassigned skill", id)
					}
				case "script":
					if result.HasError() || !strings.Contains(data, "script-ran") {
						return model.Response{}, fmt.Errorf("assigned script did not execute: %v", result.Error())
					}
				default:
					return model.Response{}, fmt.Errorf("unexpected result %q", id)
				}
			}
			return completion("verified"), nil
		})
	}
	tools := []tool.Tool{builtin.ReadFile{}, builtin.Glob{}, builtin.Search{}, bridge, sdk.RunSkillScriptTool()}
	session := phase1Session(t, dir, &sdk.Agent{
		Parameters: agentctx.AgentParameters{Model: probe("disk", "compiled", false)},
		Skills:     []skill.Definition{{Name: "disk", Description: "Disk skill", Path: diskPath}},
		Tools:      tools,
		Subagents: []*sdk.Agent{{
			Name: "child", Description: "Compiled skill user",
			Parameters:   agentctx.AgentParameters{Model: probe("compiled", "hidden", true)},
			Skills:       []skill.Definition{compiled("compiled"), compiled("hidden")},
			Capabilities: sdk.CapabilityUpdate{Skills: map[string]bool{"hidden": false}},
			Tools:        tools,
		}},
	})
	if err := session.Start("verify root"); err != nil {
		t.Fatal(err)
	}
	if result, err := session.Wait(t.Context()); err != nil || result.Text != "verified" {
		t.Fatalf("root verification: %+v, %v", result, err)
	}
	_, task, err := sdk.SpawnForTest(session, "child", "verify child", sdk.SpawnOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if result, err := task.Wait(t.Context()); err != nil || result.Text != "verified" || scriptCalls.Load() != 1 {
		t.Fatalf("child verification: %+v, %v, script calls=%d", result, err, scriptCalls.Load())
	}
}

func TestSkillReplacementCanClearCompiledGrantsAndPreserveLoaderDeny(t *testing.T) {
	for _, denyLoader := range []bool{false, true} {
		t.Run(fmt.Sprintf("deny-loader=%v", denyLoader), func(t *testing.T) {
			compiled := skill.Definition{Name: "compiled", Description: "Compiled skill", Instructions: "Compiled instructions"}
			var restore atomic.Bool
			params := agentctx.AgentParameters{Model: modelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
				want := restore.Load()
				if strings.Contains(r.SystemPrompt(), "Compiled skill") != want {
					return model.Response{}, fmt.Errorf("compiled skill prompt visibility did not follow replacement")
				}
				if strings.Contains(r.SystemPrompt(), "load_skill") != (want && !denyLoader) {
					return model.Response{}, fmt.Errorf("loader prompt visibility did not follow the assignment and explicit deny")
				}
				return completion("checked"), nil
			})}
			a := &sdk.Agent{Parameters: params, Callbacks: sdk.AgentCallbacks{
				ReloadConfig: func(context.Context, *sdk.Agent) (sdk.AgentUpdate, error) {
					var assigned []skill.Definition
					if restore.Load() {
						assigned = append(assigned, compiled)
					}
					return sdk.AgentUpdate{Skills: &assigned}, nil
				},
			}}
			if denyLoader {
				a.Capabilities.Tools = map[string]bool{"load_skill": false}
			}
			s := phase1Session(t, t.TempDir(), a)
			for _, regrant := range []bool{true, false, true} {
				restore.Store(regrant)
				h, err := s.Reload(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				if _, err := h.Wait(t.Context()); err != nil {
					t.Fatal(err)
				}
				if got := len(s.Definition().Skills); (got > 0) != regrant {
					t.Fatalf("compiled registration count %d after regrant=%v", got, regrant)
				}
				if err := s.Start("verify replacement"); err != nil {
					t.Fatal(err)
				}
				if _, err := s.Wait(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}
