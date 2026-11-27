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

	"github.com/tfukaza/zenloop/internal/tooltest"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/builtin"
)

func phase1Session(t *testing.T, dir string, a *sdk.Agent) *sdk.Session {
	t.Helper()
	s, err := sdk.NewSession(t.Context(), a, sdk.SessionConfig{WorkingDir: dir})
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

func TestPhase1SkillsReloadIsPerAgentAndPreservesCompiledRegistrations(t *testing.T) {
	dir := t.TempDir()
	phase1File(t, dir, ".agents/skills/old/SKILL.md", "---\nname: old\ndescription: Old\n---\nPRIVATE OLD BODY")
	m := modelFunc(func(context.Context, model.Request) (model.Response, error) { return completion("done"), nil })
	compiled := skill.Definition{Name: "compiled", Description: "Compiled", Instructions: "Compiled instructions"}
	root := phase1Session(t, dir, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}, Skills: []skill.Definition{compiled}, Subagents: []*sdk.Agent{{Name: "child", Description: "Child", Parameters: agentctx.AgentParameters{Model: m}, Skills: []skill.Definition{compiled}}}})
	children, err := root.Spawn(sdk.SpawnRequest{Name: "child", Instruction: "task"})
	if err != nil {
		t.Fatal(err)
	}
	child := children[0]
	phase1File(t, dir, ".agents/skills/new/SKILL.md", "---\nname: new\ndescription: New\n---\nPRIVATE NEW BODY")
	names := func(s *sdk.Session) map[string]bool {
		out := map[string]bool{}
		for _, def := range s.EffectiveDefinition().Skills {
			out[def.Name] = true
		}
		return out
	}
	if names(root)["new"] || names(child)["new"] {
		t.Fatal("new disk skill discovered without reload")
	}
	h, err := child.ReloadSkills(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !names(child)["new"] || !names(child)["compiled"] || names(root)["new"] {
		t.Fatalf("reload membership: root=%v child=%v", names(root), names(child))
	}
	phase1File(t, dir, ".agents/skills/broken/SKILL.md", "not frontmatter")
	h, err = child.ReloadSkills(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Wait(t.Context()); err == nil {
		t.Fatal("malformed skill reload succeeded")
	}
	if !names(child)["new"] || !names(child)["compiled"] || names(child)["broken"] {
		t.Fatalf("failed reload changed catalog: %v", names(child))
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
			a := &sdk.Agent{Parameters: agentctx.AgentParameters{Model: phase1ReadModel()}, Tools: []tool.Tool{builtin.ReadFile{}}, Capabilities: sdk.CapabilityUpdate{Skills: map[string]bool{"disabled": false}}}
			cfg := sdk.SessionConfig{WorkingDir: dir}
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
			for _, name := range []string{"disabled", "denied", "new-denied"} {
				if enabled, known := selected[name]; !known || enabled {
					t.Fatalf("disabled registration lost or enabled: %q %+v", name, selected)
				}
			}
			for _, name := range []string{"allowed", "new-allowed"} {
				if !selected[name] {
					t.Fatalf("allowed skill unavailable: %q %+v", name, selected)
				}
			}
			if len(s.Definition().Skills) != 5 || len(s.EffectiveDefinition().Skills) != 2 {
				t.Fatalf("catalog/selection mismatch: registered=%d effective=%d", len(s.Definition().Skills), len(s.EffectiveDefinition().Skills))
			}
			for _, name := range []string{"disabled", "denied", "new-denied"} {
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
			h, err = s.Update(t.Context(), sdk.AgentUpdate{Skills: &replacements, Capabilities: sdk.CapabilityUpdate{Skills: map[string]bool{"denied": true, "disabled": false, "new-denied": false}}})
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

func TestPhase1ChildCanDisableAutomaticallyDiscoveredCapabilitiesAtStartup(t *testing.T) {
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
				return reader.Generate(ctx, r)
			})
			childRecipe := &sdk.Agent{Name: "child", Description: "Child", Parameters: agentctx.AgentParameters{Model: childModel}, Tools: []tool.Tool{builtin.ReadFile{}}}
			if disableSkill {
				childRecipe.Capabilities.Skills = map[string]bool{"disk": false}
			} else {
				childRecipe.Capabilities.Tools = map[string]bool{"load_skill": false}
			}
			root := phase1Session(t, dir, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: reader}, Subagents: []*sdk.Agent{childRecipe}})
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

func TestPhase1SamePhysicalSkillAliasIsDeduplicated(t *testing.T) {
	dir := t.TempDir()
	phase1File(t, dir, ".agents/skills/disk/SKILL.md", "---\nname: disk\ndescription: Disk skill\n---\nPRIVATE DISK BODY")
	if err := os.Symlink(filepath.Join(dir, ".agents/skills/disk"), filepath.Join(dir, "alias")); err != nil {
		t.Fatal(err)
	}
	s := phase1Session(t, dir, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: phase1ReadModel()}, Skills: []skill.Definition{{Name: "disk", Description: "Disk skill", Path: filepath.Join(dir, "alias", "SKILL.md")}}, Tools: []tool.Tool{builtin.ReadFile{}}})
	if len(s.Definition().Skills) != 1 {
		t.Fatalf("same physical skill duplicated: %+v", s.Definition().Skills)
	}
	if got := phase1Read(t, s, "skills://disk/SKILL.md"); !strings.Contains(got, "PRIVATE DISK BODY") {
		t.Fatalf("deduplicated resource unreadable: %q", got)
	}
}

func TestPhase1UpdatedChildCanDisableAutomaticallyDiscoveredSkill(t *testing.T) {
	testPhase1NewChildDisablesDiskSkill(t, false)
}
func TestPhase1ReloadCallbackChildCanDisableAutomaticallyDiscoveredSkill(t *testing.T) {
	testPhase1NewChildDisablesDiskSkill(t, true)
}
func testPhase1NewChildDisablesDiskSkill(t *testing.T, reload bool) {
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
	childRecipe := &sdk.Agent{Name: "child", Description: "Dynamically added child", Parameters: agentctx.AgentParameters{Model: childModel}, Tools: []tool.Tool{builtin.ReadFile{}}, Capabilities: sdk.CapabilityUpdate{Skills: map[string]bool{"disk": false}}}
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
	if selected, known := child.Capabilities().Skills["disk"]; !known || selected {
		t.Fatalf("updated child selection: %+v", child.Capabilities().Skills)
	}
	if !root.Capabilities().Skills["disk"] {
		t.Fatal("updated child selection changed parent")
	}
}
