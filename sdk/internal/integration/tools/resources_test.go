package tools_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/tfukaza/zenloop/sdk/tool/background"
	filetools "github.com/tfukaza/zenloop/sdk/tool/files"

	"github.com/tfukaza/zenloop/sdk/capability"
	"github.com/tfukaza/zenloop/sdk/work"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"

	"github.com/tfukaza/zenloop/sdk/internal/integration/testkit"
)

func fileReadingModel() model.Model {
	return testkit.ModelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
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
				return testkit.Completion("READ_ERROR"), nil
			}
			return testkit.Completion(results.At(0).Data().String()), nil
		}
		if !strings.HasPrefix(last.Text(), "docs://") && !strings.HasPrefix(last.Text(), "skills://") {
			return testkit.Completion("ack"), nil
		}
		args, _ := json.Marshal(map[string]string{"path": last.Text()})
		return testkit.Batch(model.NewToolCall(model.ToolCallInput{ID: "read-doc", Name: "read", Arguments: args})), nil
	})
}
func readThroughTool(t *testing.T, s *sdk.Session, path string) string {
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

func TestDispatcherRequiresExplicitSelectionAndCompiledScripts(t *testing.T) {
	script := tooltest.Fixture{Spec: testkit.Spec("compiled_script"), Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) { return tool.Text("ok"), nil }}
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
			m := testkit.ModelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
				found := false
				for _, d := range r.Tools().All() {
					found = found || d.Name() == "run_skill_script"
				}
				if found != tc.want {
					t.Errorf("dispatcher advertised=%v want=%v", found, tc.want)
				}
				return testkit.Completion("done"), nil
			})
			a := &sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}, Skills: []skill.Definition{{Name: "compiled", Description: "Compiled skill", Instructions: "Do work", Scripts: tc.scripts}}}
			if tc.selectDispatcher {
				a.Tools = []tool.Tool{skill.Dispatcher{}}
			}
			s := testkit.OpenSession(t, a, sdk.SessionConfig{WorkingDir: t.TempDir(), DocsRoot: ".zenloop/docs"})
			if err := s.Start("go"); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Wait(t.Context()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestCompiledScriptUsesOuterCallAndBusinessArguments(t *testing.T) {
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
	m := testkit.ModelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		calls++
		switch calls {
		case 1:
			return testkit.Batch(model.NewToolCall(model.ToolCallInput{ID: "outer-call", Name: "run_skill_script", Arguments: json.RawMessage(`{"skill":"compiled","script":"echo","arguments":{"value":7}}`)})), nil
		case 2:
			result := r.Messages().At(r.Messages().Len() - 1).ToolResults().At(0)
			if result.CallID() != executionCallID {
				t.Errorf("result identity does not match execution: %q vs %q", result.CallID(), executionCallID)
			}
			if result.HasError() || result.Data().String() != `{"value":7}` {
				t.Errorf("script result=%+v", result)
			}
			return testkit.Completion("done"), nil
		default:
			t.Error("unexpected inference")
			return testkit.Completion("unexpected"), nil
		}
	})
	s := testkit.OpenSession(t, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}, Tools: []tool.Tool{skill.Dispatcher{}}, Skills: []skill.Definition{{Name: "compiled", Description: "Compiled", Instructions: "Execute echo", Scripts: []tool.Tool{script}}}}, sdk.SessionConfig{WorkingDir: t.TempDir(), DocsRoot: ".zenloop/docs"})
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

func TestDocsReloadIsPerAgentAndFileContentsStayLive(t *testing.T) {
	dir := t.TempDir()
	testkit.WriteResourceFile(t, dir, ".zenloop/docs/old.md", "ORIGINAL")
	m := fileReadingModel()
	childRecipe := &sdk.Agent{Name: "child", Description: "Child", Parameters: agentctx.AgentParameters{Model: m}, Tools: []tool.Tool{filetools.ReadFile{}}}
	root := testkit.OpenSession(t, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}, Tools: []tool.Tool{filetools.ReadFile{}}, Subagents: []*sdk.Agent{childRecipe}}, sdk.SessionConfig{WorkingDir: dir, DocsRoot: ".zenloop/docs"})
	child := testkit.StartChild(t, root, "child", "docs://old.md")
	if _, err := child.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := root.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	testkit.WriteResourceFile(t, dir, ".zenloop/docs/old.md", "EDITED")
	testkit.WriteResourceFile(t, dir, ".zenloop/docs/new.md", "NEW_DOCUMENT")
	for _, s := range []*sdk.Session{root, child} {
		if got := readThroughTool(t, s, "docs://old.md"); !strings.Contains(got, "EDITED") {
			t.Fatalf("live bytes: %q", got)
		}
		if got := readThroughTool(t, s, "docs://new.md"); got != "READ_ERROR" {
			t.Fatalf("new membership exposed before reload: %q", got)
		}
	}
	op, err := child.ReloadDocs(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := op.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := readThroughTool(t, child, "docs://new.md"); !strings.Contains(got, "NEW_DOCUMENT") {
		t.Fatalf("child reload: %q", got)
	}
	if got := readThroughTool(t, root, "docs://new.md"); got != "READ_ERROR" {
		t.Fatalf("child reload changed root: %q", got)
	}
}

func TestFullReloadFailurePreservesSettingsAndCatalog(t *testing.T) {
	dir := t.TempDir()
	testkit.WriteResourceFile(t, dir, ".zenloop/docs/disk.md", "ORIGINAL")
	var callbackCalls atomic.Int32
	s := testkit.OpenSession(t, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: fileReadingModel(), SystemPrompt: "OLD_PROMPT"}, Tools: []tool.Tool{filetools.ReadFile{}}, Callbacks: sdk.AgentCallbacks{ReloadConfig: func(_ context.Context, snapshot *sdk.Agent) (sdk.AgentUpdate, error) {
		callbackCalls.Add(1)
		snapshot.Parameters.SystemPrompt = "MUTATED_SNAPSHOT"
		prompt := "NEW_PROMPT"
		var docs fs.FS = fstest.MapFS{"disk.md": &fstest.MapFile{Data: []byte("CONFLICT")}}
		return sdk.AgentUpdate{Parameters: sdk.AgentParametersUpdate{SystemPrompt: &prompt}, Docs: &docs}, nil
	}}}, sdk.SessionConfig{WorkingDir: dir, DocsRoot: ".zenloop/docs"})
	op, err := s.Reload(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := op.Wait(t.Context()); err == nil {
		t.Fatal("conflicting docs reload succeeded")
	}
	if callbackCalls.Load() != 1 || s.Parameters().SystemPrompt != "OLD_PROMPT" {
		t.Fatalf("reload partially applied: calls=%d prompt=%q", callbackCalls.Load(), s.Parameters().SystemPrompt)
	}
	if got := readThroughTool(t, s, "docs://disk.md"); !strings.Contains(got, "ORIGINAL") {
		t.Fatalf("old catalog lost: %q", got)
	}
}

func TestCompiledBackgroundScriptSharesWaitCancelAndHookIdentity(t *testing.T) {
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
			checkHook := func(c tool.CallContext) {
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
			m := testkit.ModelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
				rounds++
				if rounds == 1 {
					return testkit.Batch(model.NewToolCall(model.ToolCallInput{ID: "launch", Name: "run_skill_script", Arguments: json.RawMessage(`{"skill":"compiled","script":"echo","arguments":{"value":7,"background":true}}`)})), nil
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
						return testkit.Batch(model.NewToolCall(model.ToolCallInput{ID: "cancel", Name: "cancel_background", Arguments: raw})), nil
					}
					close(release)
				}
				if rounds == 2 || cancelWork && rounds == 3 {
					raw, _ := json.Marshal(map[string]string{"tool_run_id": workID})
					return testkit.Batch(model.NewToolCall(model.ToolCallInput{ID: "wait", Name: "wait_tool", Arguments: raw})), nil
				}
				for _, msg := range r.Messages().All() {
					for _, result := range msg.ToolResults().All() {
						if result.Name() == "wait_tool" && result.HasError() {
							t.Errorf("wait tool rejected compiled work: %+v", result)
						}
					}
				}
				return testkit.Completion("done"), nil
			})
			s := testkit.OpenSession(t, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}, Tools: []tool.Tool{skill.Dispatcher{}, background.WaitTool{}, background.CancelBackground{}}, Skills: []skill.Definition{{Name: "compiled", Description: "Compiled", Instructions: "Run echo", Scripts: []tool.Tool{wrapped}}}, Callbacks: sdk.AgentCallbacks{BeforeTool: []tool.BeforeCallCallback{func(c tool.CallContext) error {
				if c.ToolName == "run_skill_script" {
					before.Add(1)
					checkHook(c)
				}
				return nil
			}}, AfterTool: []tool.AfterCallCallback{func(c tool.CallResultContext) {
				if c.ToolName == "run_skill_script" {
					after.Add(1)
					checkHook(c.CallContext)
				}
			}}}}, sdk.SessionConfig{WorkingDir: t.TempDir(), DocsRoot: ".zenloop/docs"})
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
	testkit.WriteResourceFile(t, dir, path, "---\nname: disk\ndescription: Disk\n---\nDisk body")
	skills := []skill.Definition{
		{Name: "disk", Description: "Disk", Path: path},
		{Name: "compiled", Description: "Compiled", Instructions: "Compiled instructions"},
	}
	reader := fileReadingModel()
	childRecipe := &sdk.Agent{Name: "child", Description: "Child", Parameters: agentctx.AgentParameters{Model: reader}, Tools: []tool.Tool{filetools.ReadFile{}}, Skills: skills}
	root := testkit.OpenSession(t, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: reader}, Subagents: []*sdk.Agent{childRecipe}}, sdk.SessionConfig{WorkingDir: dir, DocsRoot: ".zenloop/docs"})
	first := testkit.StartChild(t, root, "child", "first")
	second := testkit.StartChild(t, root, "child", "second")
	for _, child := range []*sdk.Session{first, second} {
		if _, err := child.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
	}

	testkit.WriteResourceFile(t, dir, ".agents/skills/disk/reference.md", "New reference")
	testkit.WriteResourceFile(t, dir, ".agents/skills/unassigned/SKILL.md", "malformed")
	for _, child := range []*sdk.Session{first, second} {
		if got := readThroughTool(t, child, "skills://disk"); strings.Contains(got, "reference.md") {
			t.Fatalf("new reference appeared without refresh: %s", got)
		}
	}
	h, err := first.ReloadSkills(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := readThroughTool(t, first, "skills://disk"); !strings.Contains(got, "reference.md") {
		t.Fatalf("assigned resource index did not refresh: %s", got)
	}
	if got := readThroughTool(t, second, "skills://disk"); strings.Contains(got, "reference.md") {
		t.Fatalf("refresh changed sibling's index: %s", got)
	}
	if got := readThroughTool(t, first, "skills://"); !strings.Contains(got, "compiled") || strings.Contains(got, "unassigned") {
		t.Fatalf("refresh changed skill assignments: %s", got)
	}
}

func TestReloadWaitsForToolBatchAndKeepsInFlightScriptBinding(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	entered, queued, release, callback := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	script := func(text string, hold bool) tool.Tool {
		return tooltest.Fixture{Spec: testkit.Spec("execute"), Fn: func(c tool.Context, _ json.RawMessage) (json.RawMessage, error) {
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
	m := testkit.ModelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		rounds++
		switch rounds {
		case 1:
			return testkit.Batch(invoke("old"), model.NewToolCall(model.ToolCallInput{ID: "reload", Name: "reload", Arguments: json.RawMessage(`{}`)})), nil
		case 2:
			found := false
			for _, msg := range r.Messages().All() {
				for _, result := range msg.ToolResults().All() {
					if result.Name() == "run_skill_script" {
						found = true
						if result.HasError() || testkit.ResultText(result) != "OLD" {
							t.Errorf("in-flight script binding changed: %+v", result)
						}
					}
				}
			}
			if !found {
				t.Error("missing old script result")
			}
			return testkit.Batch(invoke("new")), nil
		case 3:
			results := r.Messages().At(r.Messages().Len() - 1).ToolResults()
			if results.Len() != 1 || results.At(0).HasError() || testkit.ResultText(results.At(0)) != "NEW" {
				t.Errorf("reloaded script not used: %+v", results)
			}
			return testkit.Completion("done"), nil
		default:
			return model.Response{}, fmt.Errorf("unexpected inference %d", rounds)
		}
	})
	s := testkit.OpenSession(t, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}, Tools: []tool.Tool{skill.Dispatcher{}, sdk.ReloadTool()}, Skills: []skill.Definition{old}, Callbacks: sdk.AgentCallbacks{ReloadConfig: func(context.Context, *sdk.Agent) (sdk.AgentUpdate, error) {
		close(callback)
		skills := []skill.Definition{newScript}
		return sdk.AgentUpdate{Skills: &skills}, nil
	}, AfterTool: []tool.AfterCallCallback{func(c tool.CallResultContext) {
		if c.ToolName == "reload" {
			close(queued)
		}
	}}}}, sdk.SessionConfig{WorkingDir: t.TempDir(), DocsRoot: ".zenloop/docs"})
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

func TestSkillsReloadPreservesDisabledAndDeniedCatalogEntries(t *testing.T) {
	for _, ceiling := range []bool{false, true} {
		t.Run(map[bool]string{false: "agent policy", true: "session ceiling"}[ceiling], func(t *testing.T) {
			dir := t.TempDir()
			for _, name := range []string{"allowed", "disabled", "denied"} {
				testkit.WriteResourceFile(t, dir, ".agents/skills/"+name+"/SKILL.md", "---\nname: "+name+"\ndescription: Test skill\n---\nPRIVATE "+name)
			}
			policy := capability.Policy{Skills: capability.Rules{Deny: []string{"denied", "new-denied"}}}
			skills := []skill.Definition{
				{Name: "allowed", Description: "Allowed", Path: ".agents/skills/allowed/SKILL.md"},
				{Name: "disabled", Description: "Disabled", Path: ".agents/skills/disabled/SKILL.md"},
				{Name: "denied", Description: "Denied", Path: ".agents/skills/denied/SKILL.md"},
			}
			a := &sdk.Agent{Parameters: agentctx.AgentParameters{Model: fileReadingModel()}, Skills: skills, Tools: []tool.Tool{filetools.ReadFile{}}, Capabilities: capability.Update{Skills: map[string]bool{"disabled": false}}}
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
				testkit.WriteResourceFile(t, dir, ".agents/skills/"+name+"/SKILL.md", "---\nname: "+name+"\ndescription: New skill\n---\nPRIVATE "+name)
			}
			h, err := s.ReloadSkills(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if err := h.Wait(t.Context()); err != nil {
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
				if got := readThroughTool(t, s, "skills://"+name+"/SKILL.md"); got != "READ_ERROR" {
					t.Fatalf("disabled namespace exposed %q: %q", name, got)
				}
			}
			h, err = s.Update(t.Context(), sdk.AgentUpdate{Capabilities: capability.Update{Skills: map[string]bool{"denied": true}}})
			if err == nil {
				err = h.Wait(t.Context())
			}
			if err == nil {
				t.Fatal("denied capability re-enabled")
			}
			replacements := s.Definition().Skills
			h, err = s.Update(t.Context(), sdk.AgentUpdate{Skills: &replacements, Capabilities: capability.Update{Skills: map[string]bool{"denied": true, "disabled": false}}})
			if err == nil {
				err = h.Wait(t.Context())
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
			testkit.WriteResourceFile(t, dir, ".agents/skills/disk/SKILL.md", "---\nname: disk\ndescription: Disk skill\n---\nPRIVATE DISK BODY")
			reader := fileReadingModel()
			childModel := testkit.ModelFunc(func(ctx context.Context, r model.Request) (model.Response, error) {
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
			childRecipe := &sdk.Agent{Name: "child", Description: "Child", Parameters: agentctx.AgentParameters{Model: childModel}, Tools: []tool.Tool{filetools.ReadFile{}}, Skills: []skill.Definition{disk}}
			if disableSkill {
				childRecipe.Capabilities.Skills = map[string]bool{"disk": false}
			} else {
				childRecipe.Capabilities.Tools = map[string]bool{"load_skill": false}
			}
			root := testkit.OpenSession(t, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: reader}, Skills: []skill.Definition{disk}, Subagents: []*sdk.Agent{childRecipe}}, sdk.SessionConfig{WorkingDir: dir, DocsRoot: ".zenloop/docs"})
			child := testkit.StartChild(t, root, "child", "skills://disk/SKILL.md")
			result, err := child.Wait(t.Context())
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

func TestUpdatedChildHasNoImplicitSkill(t *testing.T) {
	testNewChildHasNoImplicitSkill(t, false)
}
func TestReloadCallbackChildHasNoImplicitSkill(t *testing.T) {
	testNewChildHasNoImplicitSkill(t, true)
}
func testNewChildHasNoImplicitSkill(t *testing.T, reload bool) {
	dir := t.TempDir()
	testkit.WriteResourceFile(t, dir, ".agents/skills/disk/SKILL.md", "---\nname: disk\ndescription: Disk skill\n---\nPRIVATE DISK BODY")
	reader := fileReadingModel()
	childModel := testkit.ModelFunc(func(ctx context.Context, r model.Request) (model.Response, error) {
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
	root := testkit.OpenSession(t, rootRecipe, sdk.SessionConfig{WorkingDir: dir, DocsRoot: ".zenloop/docs"})
	childRecipe := &sdk.Agent{Name: "child", Description: "Dynamically added child", Parameters: agentctx.AgentParameters{Model: childModel}, Tools: []tool.Tool{filetools.ReadFile{}}}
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
	if err := h.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := root.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(childRecipe.Skills) != 0 {
		t.Fatal("discovery mutated caller-owned child recipe")
	}
	child := testkit.StartChild(t, root, "child", "skills://disk/SKILL.md")
	result, err := child.Wait(t.Context())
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
	testkit.WriteResourceFile(t, dir, ".agents/skills/sentinel/SKILL.md", "---\nname: sentinel\ndescription: Sentinel\n---\nhidden")
	testkit.WriteResourceFile(t, dir, ".zenloop/docs/sentinel.md", "hidden")

	loaded, err := skill.Load(fstest.MapFS{
		"SKILL.md": &fstest.MapFile{Data: []byte("---\nname: supplied\ndescription: Supplied skill\n---\nvisible skill")},
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, workingDir := range map[string]string{"workspace": dir, "workspace-free": ""} {
		t.Run(name, func(t *testing.T) {
			session, err := sdk.NewSession(t.Context(), &sdk.Agent{
				Parameters: agentctx.AgentParameters{Model: fileReadingModel()},
				Tools:      []tool.Tool{filetools.ReadFile{}},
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
				if got := readThroughTool(t, session, path); !strings.Contains(got, want) {
					t.Errorf("%s: got %q, want %q", path, got, want)
				}
			}
		})
	}
}

func TestSkillAssignmentsScopeURIsLoaderAndCompiledScripts(t *testing.T) {
	dir := t.TempDir()
	const diskPath = ".agents/skills/disk/SKILL.md"
	testkit.WriteResourceFile(t, dir, diskPath, "---\nname: disk\ndescription: Disk skill\n---\nshared-marker")
	reads, err := tool.NewRegistry([]tool.Tool{filetools.ReadFile{}})
	if err != nil {
		t.Fatal(err)
	}
	bridgeSpec := (filetools.ReadFile{}).Definition()
	bridgeSpec.Name = "bridge_read"
	bridge := tooltest.Fixture{Spec: bridgeSpec, Fn: func(c tool.Context, args json.RawMessage) (json.RawMessage, error) {
		out, err := c.InvokeTool(c.Context, reads, model.NewToolCall(model.ToolCallInput{ID: "bridged-read", Name: "read", Arguments: args}))
		return out.Data, err
	}}
	var scriptCalls atomic.Int32
	scriptSpec := testkit.Spec("check")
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
		return testkit.ModelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
			results := r.Messages().At(r.Messages().Len() - 1).ToolResults()
			if results.Len() == 0 {
				if strings.Contains(r.SystemPrompt(), foreign+" description") || strings.Contains(r.SystemPrompt(), "shared-marker") {
					return model.Response{}, fmt.Errorf("prompt disclosed skill metadata or instructions")
				}
				uri := "skills://" + allowed + "/SKILL.md"
				calls := []model.ToolCall{
					call("glob", "glob", `{"path":"skills://","pattern":"**/SKILL.md"}`),
					call("search", "search", `{"path":"skills://","pattern":"shared-marker"}`),
					call("read", "read", `{"path":"skills://"}`),
					call("bridge", "bridge_read", fmt.Sprintf(`{"path":%q}`, uri)),
					call("bridge-foreign", "bridge_read", fmt.Sprintf(`{"path":"skills://%s/SKILL.md"}`, foreign)),
					call("load", "load_skill", fmt.Sprintf(`{"name":%q}`, allowed)),
					call("catalog", "load_skill", `{}`),
					call("foreign", "load_skill", fmt.Sprintf(`{"name":%q}`, foreign)),
					call("unknown", "load_skill", `{"name":"unknown"}`),
				}
				if scripts {
					calls = append(calls,
						call("script", "run_skill_script", fmt.Sprintf(`{"skill":%q,"script":"check","arguments":{}}`, allowed)),
						call("script-foreign", "run_skill_script", fmt.Sprintf(`{"skill":%q,"script":"check","arguments":{}}`, foreign)),
					)
				}
				return testkit.Batch(calls...), nil
			}
			ids := []string{"glob", "search", "read", "bridge", "bridge-foreign", "load", "catalog", "foreign", "unknown"}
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
				case "catalog":
					if result.HasError() || !strings.Contains(data, allowed) || strings.Contains(data, foreign) || strings.Contains(data, "shared-marker") {
						return model.Response{}, fmt.Errorf("unexpected skill catalog %s: %v", data, result.Error())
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
			return testkit.Completion("verified"), nil
		})
	}
	tools := []tool.Tool{filetools.ReadFile{}, filetools.Glob{}, filetools.Search{}, bridge, skill.Dispatcher{}}
	session := testkit.OpenSession(t, &sdk.Agent{
		Parameters: agentctx.AgentParameters{Model: probe("disk", "compiled", false)},
		Skills:     []skill.Definition{{Name: "disk", Description: "Disk skill", Path: diskPath}},
		Tools:      tools,
		Subagents: []*sdk.Agent{{
			Name: "child", Description: "Compiled skill user",
			Parameters:   agentctx.AgentParameters{Model: probe("compiled", "hidden", true)},
			Skills:       []skill.Definition{compiled("compiled"), compiled("hidden")},
			Capabilities: capability.Update{Skills: map[string]bool{"hidden": false}},
			Tools:        tools,
		}},
	}, sdk.SessionConfig{WorkingDir: dir, DocsRoot: ".zenloop/docs"})
	if err := session.Start("verify root"); err != nil {
		t.Fatal(err)
	}
	if result, err := session.Wait(t.Context()); err != nil || result.Text != "verified" {
		t.Fatalf("root verification: %+v, %v", result, err)
	}
	child := testkit.StartChild(t, session, "child", "verify child")
	if result, err := child.Wait(t.Context()); err != nil || result.Text != "verified" || scriptCalls.Load() != 1 {
		t.Fatalf("child verification: %+v, %v, script calls=%d", result, err, scriptCalls.Load())
	}
}

func TestSkillReplacementCanClearCompiledGrantsAndPreserveLoaderDeny(t *testing.T) {
	for _, denyLoader := range []bool{false, true} {
		t.Run(fmt.Sprintf("deny-loader=%v", denyLoader), func(t *testing.T) {
			compiled := skill.Definition{Name: "compiled", Description: "Compiled skill", Instructions: "Compiled instructions"}
			var restore atomic.Bool
			params := agentctx.AgentParameters{Model: testkit.ModelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
				want := restore.Load()
				available := false
				for _, message := range r.Messages().All() {
					if message.Role() == model.Developer && strings.Contains(message.Text(), `key="skills/compiled"`) {
						available = strings.Contains(message.Text(), `state="available"`)
					}
				}
				if strings.Contains(r.SystemPrompt(), "Compiled skill") || available != want {
					return model.Response{}, fmt.Errorf("compiled skill prompt visibility did not follow replacement")
				}
				hasLoader := false
				for _, definition := range r.Tools().All() {
					hasLoader = hasLoader || definition.Name() == "load_skill"
				}
				if hasLoader != (want && !denyLoader) {
					return model.Response{}, fmt.Errorf("loader prompt visibility did not follow the assignment and explicit deny")
				}
				return testkit.Completion("checked"), nil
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
			s := testkit.OpenSession(t, a, sdk.SessionConfig{WorkingDir: t.TempDir(), DocsRoot: ".zenloop/docs"})
			for _, regrant := range []bool{true, false, true} {
				restore.Store(regrant)
				h, err := s.Reload(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				if err := h.Wait(t.Context()); err != nil {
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
