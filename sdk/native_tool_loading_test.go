package sdk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/capability"
	"github.com/tfukaza/zenloop/sdk/internal/toolreplay"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"
)

type loadingModel struct {
	deferredModel
	capabilities model.ToolLoadingCapabilities
	hosted       bool
}

func (m loadingModel) ToolLoadingCapabilities() model.ToolLoadingCapabilities { return m.capabilities }

func (m loadingModel) ToolHooks() model.ToolHooks {
	return model.ToolHooks{HostedDeferredSearch: func() bool { return m.hosted }}
}

func TestHostedToolEvidenceIgnoresLocalMode(t *testing.T) {
	calls := 0
	m := loadingModel{
		hosted:       true,
		capabilities: model.ToolLoadingCapabilities{InlineUpdates: true},
	}
	m.deferredModel = func(_ context.Context, req model.Request) (model.Response, error) {
		calls++
		if calls > 2 {
			return model.Response{}, fmt.Errorf("unexpected generation %d", calls)
		}
		found := map[string]bool{}
		for _, def := range req.Tools().All() {
			switch def.Name() {
			case "tool_search", "load_tools":
				return model.Response{}, fmt.Errorf("local discovery tool enabled: %s", def.Name())
			case "native_lookup", "private_lookup":
				found[def.Name()] = def.Deferred()
			}
		}
		for _, name := range []string{"native_lookup", "private_lookup"} {
			if !found[name] || strings.Contains(req.SystemPrompt(), name) {
				return model.Response{}, fmt.Errorf("wrong hosted discovery for %s", name)
			}
			if calls == 1 {
				for _, msg := range req.Messages().All() {
					if strings.Contains(msg.Text(), name) {
						return model.Response{}, fmt.Errorf("advertised hosted tool %s in message", name)
					}
				}
			}
		}
		if calls == 2 {
			results := latestDeferredToolResults(req)
			if results.Len() != 2 || results.At(0).HasError() || results.At(1).HasError() {
				return model.Response{}, fmt.Errorf("hosted retrieval did not expose both tools: %v", results)
			}
			return deferredComplete(), nil
		}
		response := deferredBatch(deferredCall("native", "native_lookup", "{}"), deferredCall("private", "private_lookup", "{}"))
		response.LoadedTools = []string{"native_lookup", "private_lookup"}
		return response, nil
	}
	session, err := NewSession(t.Context(), &Agent{
		Parameters: agentctx.AgentParameters{Model: m},
		DeferredTools: []DeferredTool{
			{Tool: deferredFixture("native_lookup"), Mode: DeferredToolSuggested},
			{Tool: deferredFixture("private_lookup"), Mode: DeferredToolHidden},
		},
	}, SessionConfig{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close(context.Background()) })
	if err = session.Start("look up"); err != nil {
		t.Fatal(err)
	}
	if _, err = session.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("model calls = %d, want 2", calls)
	}
}

func TestPortableDeferredDirectory(t *testing.T) {
	for _, mode := range []DeferredToolMode{"", DeferredToolSuggested} {
		t.Run("mode="+string(mode), func(t *testing.T) {
			fixture := deferredFixture("public_lookup").(tooltest.Fixture)
			fixture.Spec.Description += "\nLong implementation detail."
			var startupPrompt string
			var calls int
			m := deferredModel(func(_ context.Context, req model.Request) (model.Response, error) {
				calls++
				prompt := req.SystemPrompt()
				if strings.Contains(prompt, "lookup public_lookup") != (mode == DeferredToolSuggested) {
					return model.Response{}, fmt.Errorf("unexpected startup list: %s", prompt)
				}
				text := prompt
				removed := false
				for _, msg := range req.Messages().All() {
					if msg.Role() != model.Tool {
						text += msg.Text()
						removed = removed || strings.Contains(msg.Text(), `key="deferred_tools/public_lookup"`) && strings.Contains(msg.Text(), `state="removed"`)
					}
				}
				for _, forbidden := range []string{"Long implementation detail", "input_secret", "private_lookup", "blocked_lookup", "direct_lookup"} {
					if strings.Contains(text, forbidden) {
						return model.Response{}, fmt.Errorf("unexpected tool metadata %q in %s", forbidden, text)
					}
				}
				for _, def := range req.Tools().All() {
					if def.Name() == "direct_lookup" || def.Name() == "public_lookup" {
						if !strings.Contains(def.Parameters().String(), "input_secret") {
							return model.Response{}, fmt.Errorf("missing schema for %s", def.Name())
						}
					}
				}
				if !hasDeferred(req, "direct_lookup") || hasDeferred(req, "public_lookup") != (calls == 2) ||
					hasDeferred(req, "private_lookup") || hasDeferred(req, "blocked_lookup") {
					return model.Response{}, fmt.Errorf("unexpected native definitions: %v", req.Tools())
				}
				if calls == 1 {
					startupPrompt = prompt
					return deferredBatch(deferredCall("load", "load_tools", `{"names":["public_lookup"]}`)), nil
				}
				if prompt != startupPrompt || removed != (mode == DeferredToolSuggested) {
					return model.Response{}, fmt.Errorf("incorrect catalog update: %s", text)
				}
				return deferredComplete(), nil
			})
			session, err := NewSession(t.Context(), &Agent{
				Parameters: agentctx.AgentParameters{Model: m},
				Tools:      []tool.Tool{tooltest.Search(), deferredFixture("direct_lookup")},
				DeferredTools: []DeferredTool{
					{Tool: fixture, Mode: mode},
					{Tool: deferredFixture("blocked_lookup"), Mode: DeferredToolSuggested},
					{Tool: deferredFixture("private_lookup"), Mode: DeferredToolHidden},
				},
				Policy: capability.Policy{Tools: capability.Rules{Deny: []string{"blocked_lookup"}}},
			}, SessionConfig{})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = session.Close(context.Background()) })
			if err := session.Start("inspect directory"); err != nil {
				t.Fatal(err)
			}
			if _, err := session.Wait(t.Context()); err != nil {
				t.Fatal(err)
			}
			if calls != 2 {
				t.Fatalf("model calls = %d, want 2", calls)
			}
		})
	}
}

type geminiLoadingModel struct{ loadingModel }

func (geminiLoadingModel) ProviderID() string { return "google" }

func (geminiLoadingModel) ToolHooks() model.ToolHooks {
	return model.ToolHooks{ProjectToolRequest: func(_ context.Context, req model.Request) (model.ToolRequestProjection, error) {
		in := req.Input()
		in.Tools = nil
		for _, definition := range req.ActiveTools().All() {
			if !definition.Deferred() {
				in.Tools = append(in.Tools, definition)
			}
		}
		return model.ToolRequestProjection{Request: model.NewRequest(in)}, nil
	}}
}

func TestGoogleClientReloadsAfterRevocation(t *testing.T) {
	step := 0
	m := geminiLoadingModel{loadingModel{capabilities: model.ToolLoadingCapabilities{HybridSearch: true}}}
	m.deferredModel = func(_ context.Context, req model.Request) (model.Response, error) {
		step++
		if hasDeferred(req, "private_lookup") || hasDeferred(req, "load_tools") {
			return model.Response{}, fmt.Errorf("client retrieval leaked a declaration")
		}
		switch step {
		case 1:
			reply := deferredBatch(deferredCall("native-search", "tool_search", `{"filter":"private_lookup"}`))
			reply.Message = reply.Message.WithReplay(model.NewReplay("google", "deferred-test", "test", []model.JSON{
				model.NewJSON([]byte(`{"type":"function_call","id":"native-search","name":"tool_search","arguments":{"filter":"private_lookup"},"signature":"fixture"}`)),
			}))
			return reply, nil
		case 2:
			result := latestDeferredToolResult(req)
			if result.SchemaTools().Len() != 1 || result.SchemaTools().At(0).Name() != "private_lookup" {
				return model.Response{}, fmt.Errorf("client search omitted the authorized schema: %v", result)
			}
			return deferredBatch(deferredCall("first-use", "private_lookup", "{}")), nil
		case 3, 5:
			if result := latestDeferredToolResult(req); result.HasError() != (step == 5) {
				return model.Response{}, fmt.Errorf("incorrect tool outcome on step %d: %v", step, result)
			}
			return deferredComplete(), nil
		case 4:
			return deferredBatch(deferredCall("stale-use", "private_lookup", "{}")), nil
		default:
			return model.Response{}, fmt.Errorf("unexpected generation")
		}
	}
	session, err := NewSession(t.Context(), &Agent{Parameters: agentctx.AgentParameters{Model: m}, Tools: []tool.Tool{tooltest.Search("private_lookup")}, DeferredTools: []DeferredTool{{Tool: deferredFixture("private_lookup"), Mode: DeferredToolHidden}}}, SessionConfig{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close(context.Background()) })
	run := func() {
		t.Helper()
		if err := session.Start("start"); err != nil {
			t.Fatal(err)
		}
		if _, err := session.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	run()
	for _, enabled := range []bool{false, true} {
		handle, err := session.Update(t.Context(), AgentUpdate{Capabilities: capability.Update{Tools: map[string]bool{"private_lookup": enabled}}})
		if err != nil {
			t.Fatal(err)
		}
		if err := handle.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	run()
	if step != 5 {
		t.Fatalf("model calls = %d, want 5", step)
	}
}

func TestAssignedToolReplacementKeepsSelectionsAndUsesCurrentHandler(t *testing.T) {
	makeTool := func(name, reply string, regional bool) tool.Tool {
		schema := map[string]any{"type": "object", "additionalProperties": false}
		if regional {
			schema["properties"] = map[string]any{"region": map[string]any{"type": "string"}}
			schema["required"] = []string{"region"}
		}
		return tooltest.Fixture{
			Spec: tool.Definition{Name: name, Description: "Look up " + name, Parameters: schema, OutputSchema: map[string]any{"type": "object"}},
			Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) {
				return json.Marshal(map[string]string{"handler": reply})
			},
		}
	}
	step := 0
	m := loadingModel{capabilities: model.ToolLoadingCapabilities{InlineUpdates: true}}
	m.deferredModel = func(_ context.Context, r model.Request) (model.Response, error) {
		step++
		active := toolreplay.DefinitionsByName(r.ActiveTools())
		switch step {
		case 1:
			if active["lookup"].Name() == "" || active["removed"].Name() == "" || active["disabled"].Name() != "" {
				return model.Response{}, errors.New("incorrect startup selections")
			}
			return deferredBatch(deferredCall("initial", "lookup", "{}")), nil
		case 2, 4, 6:
			results := latestDeferredToolResults(r)
			expected := []string{"old", "new", "same schema"}[(step-2)/2]
			if results.At(0).HasError() || !strings.Contains(results.At(0).Data().String(), expected) {
				return model.Response{}, fmt.Errorf("wrong handler on step %d: %v", step, results.At(0))
			}
			if step == 4 && (!results.At(1).HasError() || !results.At(2).HasError()) {
				return model.Response{}, errors.New("stale or disabled call was executed")
			}
			return deferredComplete(), nil
		case 3:
			change := r.ToolUpdates().At(r.ToolUpdates().Len() - 1)
			if change.BeforeMessage != r.Messages().Len() || change.Added.Len() != 1 ||
				!strings.Contains(change.Added.At(0).Parameters().String(), `"required":["region"]`) ||
				change.Removed.Len() != 1 || change.Removed.At(0) != "removed" ||
				active["removed"].Name() != "" || active["disabled"].Name() != "" {
				return model.Response{}, errors.New("replacement and removal were not projected together")
			}
			return deferredBatch(deferredCall("replacement", "lookup", `{"region":"west"}`),
				deferredCall("stale", "removed", "{}"), deferredCall("still-disabled", "disabled", "{}")), nil
		case 5:
			if r.ToolUpdates().Len() != 1 || r.ToolUpdates().At(0).BeforeMessage >= r.Messages().Len() {
				return model.Response{}, errors.New("a handler-only change rewrote the schema history")
			}
			return deferredBatch(deferredCall("handler", "lookup", `{"region":"west"}`)), nil
		default:
			return model.Response{}, errors.New("unexpected provider call")
		}
	}
	disabled := makeTool("disabled", "disabled", false)
	candidate := &Agent{
		Parameters:   agentctx.AgentParameters{Model: m},
		Capabilities: capability.Update{Tools: map[string]bool{"disabled": false}},
		Tools:        []tool.Tool{makeTool("lookup", "old", false), disabled, makeTool("removed", "removed", false)},
	}
	s, err := NewSession(t.Context(), candidate, SessionConfig{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	run := func() {
		t.Helper()
		if err := s.Start("look up"); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	run()
	for _, handler := range []string{"new", "same schema"} {
		tools := []tool.Tool{makeTool("lookup", handler, true), disabled}
		update, err := s.Update(t.Context(), AgentUpdate{Tools: &tools})
		if err != nil {
			t.Fatal(err)
		}
		if err := update.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
		run()
	}
	if step != 6 {
		t.Fatalf("provider calls = %d, want 6", step)
	}
}

type hookedToolModel struct {
	deferredModel
	hooks model.ToolHooks
}

func (m hookedToolModel) ToolHooks() model.ToolHooks { return m.hooks }

func TestToolSessionBindingSurvivesChangingModels(t *testing.T) {
	bound := func(mode string) model.Model {
		return hookedToolModel{deferredModel: func(context.Context, model.Request) (model.Response, error) {
			return deferredComplete(), nil
		}, hooks: model.ToolHooks{ValidateToolSession: func() (model.ToolSessionBinding, error) {
			return model.ToolSessionBinding{Key: "example schema protocol", Value: mode}, nil
		}}}
	}
	first, different := bound("find"), bound("hosted")
	s, err := NewSession(t.Context(), &Agent{Parameters: agentctx.AgentParameters{Model: first}}, SessionConfig{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	apply := func(next model.Model) error {
		handle, err := s.Update(t.Context(), AgentUpdate{Parameters: AgentParametersUpdate{Model: &next}})
		if err != nil {
			return err
		}
		err = handle.Wait(t.Context())
		return err
	}
	if err := apply(different); err == nil || !strings.Contains(err.Error(), "fixed for the session") {
		t.Fatalf("initial protocol changed: %v", err)
	}
	portable := deferredModel(func(context.Context, model.Request) (model.Response, error) { return deferredComplete(), nil })
	if err := apply(portable); err != nil {
		t.Fatal(err)
	}
	if err := apply(different); err == nil || !strings.Contains(err.Error(), "fixed for the session") {
		t.Fatalf("protocol changed after selecting another model: %v", err)
	}
	if err := s.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	saved := s.agentCheckpointLocked()
	s.mu.Unlock()
	data, err := json.Marshal(saved)
	if err != nil {
		t.Fatal(err)
	}
	var recovered AgentCheckpoint
	if err := json.Unmarshal(data, &recovered); err != nil {
		t.Fatal(err)
	}
	restored, err := RestoreSession(t.Context(), &Agent{Parameters: agentctx.AgentParameters{Model: portable}},
		SessionConfig{}, RestoreState{Agents: []AgentCheckpoint{recovered}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = restored.Close(context.Background()) })
	change, err := restored.Update(t.Context(), AgentUpdate{Parameters: AgentParametersUpdate{Model: &different}})
	if err != nil {
		t.Fatal(err)
	}
	if err := change.Wait(t.Context()); err == nil || !strings.Contains(err.Error(), "fixed for the session") {
		t.Fatalf("checkpoint bypassed the provider's binding: %v", err)
	}
	restoredOriginal, err := restored.Update(t.Context(), AgentUpdate{Parameters: AgentParametersUpdate{Model: &first}})
	if err != nil {
		t.Fatal(err)
	}
	if err := restoredOriginal.Wait(t.Context()); err != nil {
		t.Fatalf("restored binding rejected the original mode: %v", err)
	}
	if err := apply(first); err != nil {
		t.Fatalf("original protocol no longer accepted: %v", err)
	}
}

type countedToolHookModel struct{ hookedToolModel }

func (countedToolHookModel) CountInputTokens(context.Context, model.Request) (model.TokenCount, error) {
	return model.TokenCount{Known: true, Tokens: 32}, nil
}

func TestSelectedContextCandidateReusesToolProjection(t *testing.T) {
	var counted model.Request
	projections := 0
	m := countedToolHookModel{hookedToolModel{
		deferredModel: func(_ context.Context, req model.Request) (model.Response, error) {
			if !req.Equal(counted) {
				return model.Response{}, errors.New("dispatch projected the counted candidate again")
			}
			return deferredComplete(), nil
		},
		hooks: model.ToolHooks{ProjectToolRequest: func(_ context.Context, req model.Request) (model.ToolRequestProjection, error) {
			projections++
			in := req.Input()
			in.SystemPrompt += fmt.Sprintf("\nProvider projection %d", projections)
			return model.ToolRequestProjection{Request: model.NewRequest(in)}, nil
		}},
	}}
	s, err := NewSession(t.Context(), &Agent{
		Parameters: agentctx.AgentParameters{Model: m},
		Callbacks: AgentCallbacks{ManageContext: func(ctx ContextManagementContext) error {
			in := ctx.Window.Input()
			in.Messages = append(in.Messages, ContextMessage{Message: model.NewMessage(model.MessageInput{Role: model.User, Text: "selected candidate"})})
			selected := NewContextWindow(in)
			prepared, err := ctx.PrepareWindow(selected)
			if err != nil {
				return err
			}
			if _, err := prepared.TokenCount(ctx); err != nil {
				return err
			}
			counted = prepared.Request()
			in.Messages[len(in.Messages)-1].Message = model.NewMessage(model.MessageInput{Role: model.User, Text: "discarded candidate"})
			if _, err := ctx.PrepareWindow(NewContextWindow(in)); err != nil {
				return err
			}
			return ctx.Editor.Replace(selected)
		}},
	}, SessionConfig{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	if err := s.Start("initial request"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if projections != 3 || !strings.Contains(counted.SystemPrompt(), "Provider projection 2") {
		t.Fatalf("wrong projection selected over %d calls", projections)
	}
}

func TestDeferredDirectorySectionValidation(t *testing.T) {
	for _, obsolete := range []string{"tools", "deferred_tools"} {
		if err := ValidateSystemPromptSections([]string{obsolete}); err == nil {
			t.Fatalf("accepted superseded %s section", obsolete)
		}
	}
}

func TestDeferredCheckpointMatchesDefinition(t *testing.T) {
	m := deferredModel(func(context.Context, model.Request) (model.Response, error) {
		return deferredComplete(), nil
	})
	makeSession := func(fixture tool.Tool) *Session {
		t.Helper()
		s, err := NewSession(t.Context(), &Agent{
			Parameters:    agentctx.AgentParameters{Model: m},
			Tools:         []tool.Tool{tooltest.Search()},
			DeferredTools: []DeferredTool{{Tool: fixture}},
		}, SessionConfig{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close(context.Background()) })
		return s
	}
	fixture := deferredFixture("lookup").(tooltest.Fixture)
	original := makeSession(fixture)
	original.configuration.loadedTools = map[string]bool{"lookup": true}
	saved := original.agentCheckpointLocked()
	if len(saved.LoadedTools) != 1 || saved.LoadedTools[0].Fingerprint == "" {
		t.Fatalf("missing checkpoint fingerprint: %v", saved.LoadedTools)
	}
	same := makeSession(fixture)
	fixture.Spec.Description = "different description"
	replaced := makeSession(fixture)
	for _, tc := range []struct {
		session    *Session
		wantLoaded bool
	}{{same, true}, {replaced, false}} {
		if err := tc.session.restoreCheckpoint(saved); err != nil {
			t.Fatal(err)
		}
		if got := tc.session.configuration.loadedTools["lookup"]; got != tc.wantLoaded {
			t.Fatalf("restored loaded state = %t, want %t", got, tc.wantLoaded)
		}
	}
}

func TestDeferredModeUpdateKeepsStartupPromptStable(t *testing.T) {
	var firstPrompt string
	calls := 0
	name := "lookup_update"
	m := deferredModel(func(_ context.Context, req model.Request) (model.Response, error) {
		calls++
		if calls == 1 {
			firstPrompt = req.SystemPrompt()
			for _, msg := range req.Messages().All() {
				if strings.Contains(msg.Text(), name) {
					return model.Response{}, errors.New("pre-start mode changes leaked into conversation")
				}
			}
			if !strings.Contains(firstPrompt, "lookup "+name) {
				return model.Response{}, fmt.Errorf("missing startup suggestion for %s", name)
			}
		} else {
			if req.SystemPrompt() != firstPrompt {
				return model.Response{}, errors.New("changing discovery mode rewrote startup prompt")
			}
			removed := false
			for _, msg := range req.Messages().All() {
				removed = removed || strings.Contains(msg.Text(), `key="deferred_tools/lookup_update"`) && strings.Contains(msg.Text(), `state="removed"`)
			}
			if !removed || hasDeferred(req, name) {
				return model.Response{}, errors.New("mode change did not retire the suggestion")
			}
		}
		return deferredComplete(), nil
	})
	fixture := deferredFixture(name)
	session, err := NewSession(t.Context(), &Agent{
		Parameters:    agentctx.AgentParameters{Model: m},
		Tools:         []tool.Tool{tooltest.Search()},
		DeferredTools: []DeferredTool{{Tool: fixture, Mode: DeferredToolSuggested}},
	}, SessionConfig{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close(context.Background()) })
	run := func(task string) {
		t.Helper()
		if err := session.Start(task); err != nil {
			t.Fatal(err)
		}
		if _, err := session.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	setMode := func(mode DeferredToolMode) {
		t.Helper()
		update, err := session.Update(t.Context(), AgentUpdate{
			DeferredTools: new([]DeferredTool{{Tool: fixture, Mode: mode}}),
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := update.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	setMode(DeferredToolHidden)
	setMode(DeferredToolSuggested)
	run("initial request")
	setMode(DeferredToolHidden)
	run("follow-up")
	if calls != 2 {
		t.Fatalf("model calls = %d, want 2", calls)
	}
}

func TestDeferredToolRegistrationValidation(t *testing.T) {
	lookup := deferredFixture("lookup")
	for _, tc := range []struct {
		name      string
		direct    []tool.Tool
		deferred  []DeferredTool
		wantError string
	}{
		{name: "unknown mode", deferred: []DeferredTool{{Tool: lookup, Mode: "eager"}}, wantError: "unknown mode"},
		{name: "duplicate registration", direct: []tool.Tool{lookup}, deferred: []DeferredTool{{Tool: lookup}}, wantError: "duplicate tool"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := deferredModel(func(context.Context, model.Request) (model.Response, error) {
				return deferredComplete(), nil
			})
			session, err := NewSession(t.Context(), &Agent{
				Parameters: agentctx.AgentParameters{Model: m},
				Tools:      tc.direct, DeferredTools: tc.deferred,
			}, SessionConfig{})
			if session != nil {
				_ = session.Close(context.Background())
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("registration error = %v, want %q", err, tc.wantError)
			}
		})
	}
}

func TestMCPHelperCannotReachUnattachedServer(t *testing.T) {
	dispatches := 0
	helper := deferredFixture("read_mcp_resource").(tooltest.Fixture)
	helper.Spec.Parameters = map[string]any{
		"type": "object", "properties": map[string]any{"server": map[string]any{"type": "string"}},
		"required": []string{"server"},
	}
	calls := 0
	m := deferredModel(func(_ context.Context, req model.Request) (model.Response, error) {
		calls++
		if strings.Contains(req.SystemPrompt(), "unattached") {
			return model.Response{}, fmt.Errorf("unattached server advertised in system prompt")
		}
		if calls == 1 {
			return deferredBatch(deferredCall("forged", "read_mcp_resource", `{"server":"unattached"}`)), nil
		}
		for _, message := range req.Messages().All() {
			for _, result := range message.ToolResults().All() {
				if result.Name() == "read_mcp_resource" && result.HasError() && strings.Contains(result.Error().Message, "not attached") {
					return deferredComplete(), nil
				}
			}
		}
		return model.Response{}, fmt.Errorf("forged helper call was not rejected")
	})
	wrapped, err := tool.WithExecution(recordingMCPHelper{Fixture: helper, dispatches: &dispatches}, tool.ExecutionOptions{Mode: tool.ModelChoice})
	if err != nil {
		t.Fatal(err)
	}
	session, err := NewSession(t.Context(), &Agent{
		Parameters: agentctx.AgentParameters{Model: m, SystemPromptSections: []string{"mcp"}},
		MCPServers: []MCPServer{{Name: "attached", Direct: true, Helpers: []tool.Tool{wrapped}}},
	}, SessionConfig{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close(context.Background()) })
	if err := session.Start("Read a resource"); err != nil {
		t.Fatal(err)
	}
	if _, err := session.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if dispatches != 0 || calls != 2 {
		t.Fatalf("helper dispatches = %d, model calls = %d", dispatches, calls)
	}
}

type recordingMCPHelper struct {
	tooltest.Fixture
	dispatches *int
}

func (h recordingMCPHelper) Execute(tool.Context, json.RawMessage) (tool.Result, error) {
	(*h.dispatches)++
	return tool.Result{}, fmt.Errorf("unexpected MCP helper dispatch")
}

func TestToolSearchConfigurationAndResultContract(t *testing.T) {
	lookup := deferredFixture("lookup")
	background, err := tool.WithExecution(tooltest.Search(), tool.ExecutionOptions{Mode: tool.BackgroundOnly})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, want               string
		hosted                   bool
		search                   tool.Tool
		deferredSearch, disabled bool
	}{
		{name: "portable requires search", want: "require an enabled direct tool_search"},
		{name: "hosted rejects a search registration", hosted: true, search: tooltest.Search(), want: "rejects a tool_search"},
		{name: "hosted rejects a disabled search registration", hosted: true, search: tooltest.Search(), disabled: true, want: "rejects a tool_search"},
		{name: "deferred search is rejected", search: tooltest.Search(), deferredSearch: true, want: "enabled and direct"},
		{name: "disabled search is rejected", search: tooltest.Search(), disabled: true, want: "enabled and direct"},
		{name: "search must be foreground", search: background, want: "foreground"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recipe := Agent{Parameters: agentctx.AgentParameters{Model: loadingModel{hosted: tc.hosted}}, DeferredTools: []DeferredTool{{Tool: lookup}}}
			if tc.deferredSearch {
				recipe.DeferredTools = append(recipe.DeferredTools, DeferredTool{Tool: tc.search})
			} else if tc.search != nil {
				recipe.Tools = []tool.Tool{tc.search}
			}
			if tc.disabled {
				recipe.Capabilities.Tools = map[string]bool{model.ToolSearchName: false}
			}
			if _, err := prepareDefinition(recipe, capability.Policy{}); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("validation: %v, want %q", err, tc.want)
			}
		})
	}

	for _, tc := range []struct{ body, want string }{
		{`{"tools":[]}`, ""},
		{`{"tools":["lookup"]}`, ""},
		{`{"tools":["lookup","lookup"]}`, "output"},
		{`{"tools":[{}]}`, "output"},
		{`{"tools":null}`, "output"},
		{`{}`, "output"},
		{`{"tools":["lookup"],"extra":true}`, "output"},
		{`{"tools":["unknown"]}`, "unavailable deferred tool"},
		{`{"tools":["eager"]}`, "unavailable deferred tool"},
		{`{"tools":["denied"]}`, "unavailable deferred tool"},
	} {
		t.Run(tc.body, func(t *testing.T) {
			search := tooltest.Search()
			search.Fn = func(tool.Context, json.RawMessage) (json.RawMessage, error) { return json.RawMessage(tc.body), nil }
			round := 0
			m := deferredModel(func(_ context.Context, r model.Request) (model.Response, error) {
				round++
				if round == 1 {
					return deferredBatch(deferredCall("search", model.ToolSearchName, "{}")), nil
				}
				result := latestDeferredToolResult(r)
				if result.HasError() != (tc.want != "") || (result.HasError() && !strings.Contains(result.Error().Message, tc.want)) ||
					result.SchemaTools().Len() != 0 || hasDeferred(r, "lookup") {
					return model.Response{}, fmt.Errorf("unexpected portable search result: %s", result.Envelope())
				}
				return deferredComplete(), nil
			})
			session, err := NewSession(t.Context(), &Agent{
				Parameters:    agentctx.AgentParameters{Model: m},
				Tools:         []tool.Tool{search, deferredFixture("eager")},
				DeferredTools: []DeferredTool{{Tool: lookup}, {Tool: deferredFixture("denied")}},
				Capabilities:  capability.Update{Tools: map[string]bool{"denied": false}},
			}, SessionConfig{})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = session.Close(context.Background()) })
			if err := session.Start("Search"); err != nil {
				t.Fatal(err)
			}
			if _, err := session.Wait(t.Context()); err != nil {
				t.Fatal(err)
			}
		})
	}

	base, err := prepareDefinition(Agent{
		Parameters: agentctx.AgentParameters{Model: loadingModel{}},
		Tools:      []tool.Tool{tooltest.Search()}, DeferredTools: []DeferredTool{{Tool: lookup}},
	}, capability.Policy{})
	if err != nil {
		t.Fatal(err)
	}
	hosted := model.Model(loadingModel{hosted: true})
	if _, err := prepareUpdate(t.Context(), base, AgentUpdate{Parameters: AgentParametersUpdate{Model: &hosted}}); err == nil || !strings.Contains(err.Error(), "rejects a tool_search") {
		t.Fatalf("model-only update missed discovery validation: %v", err)
	}
}
