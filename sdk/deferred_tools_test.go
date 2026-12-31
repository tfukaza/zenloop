package sdk

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/capability"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"
)

type deferredModel func(context.Context, model.Request) (model.Response, error)

func (deferredModel) ModelID() string { return "deferred-test" }
func (m deferredModel) Generate(c context.Context, r model.Request) (model.Response, error) {
	return m(c, r)
}
func deferredFixture(name string) tool.Tool {
	return tooltest.Fixture{Spec: tool.Definition{Name: name, Description: "lookup " + name, Parameters: map[string]any{"type": "object", "properties": map[string]any{"input_secret": map[string]any{"type": "string"}}}, OutputSchema: map[string]any{"type": "object", "properties": map[string]any{"output_marker": map[string]any{"type": "string"}}}}, Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) { return json.RawMessage(`{}`), nil }}
}
func deferredCall(id, name, args string) model.ToolCall {
	return model.NewToolCall(model.ToolCallInput{ID: id, Name: name, Arguments: json.RawMessage(args)})
}
func deferredBatch(calls ...model.ToolCall) model.Response {
	return model.Response{StopReason: model.ToolCalls, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: calls})}
}
func deferredComplete() model.Response {
	return model.Response{StopReason: model.Complete, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"})}
}
func hasDeferred(r model.Request, name string) bool {
	for _, d := range r.Tools().All() {
		if d.Name() == name {
			return true
		}
	}
	return false
}

func latestDeferredToolResults(r model.Request) model.List[model.ToolResult] {
	for i := r.Messages().Len() - 1; i >= 0; i-- {
		msg := r.Messages().At(i)
		if msg.Role() == model.Tool {
			return msg.ToolResults()
		}
	}
	return model.List[model.ToolResult]{}
}

func latestDeferredToolResult(r model.Request) model.ToolResult {
	results := latestDeferredToolResults(r)
	if results.Len() == 0 {
		return model.ToolResult{}
	}
	return results.At(0)
}

func TestDeferredNativeBatchBoundaryAndPersistence(t *testing.T) {
	step := 0
	m := deferredModel(func(_ context.Context, r model.Request) (model.Response, error) {
		step++
		if strings.Contains(r.SystemPrompt(), "input_secret") {
			return model.Response{}, fmt.Errorf("input schema duplicated in system prompt")
		}
		switch step {
		case 1:
			if hasDeferred(r, "alpha") || hasDeferred(r, "beta") || !hasDeferred(r, "tool_search") {
				return model.Response{}, fmt.Errorf("initial exposure wrong")
			}
			return deferredBatch(deferredCall("search", "tool_search", `{"filter":"alpha"}`)), nil
		case 2:
			data := latestDeferredToolResult(r).Data().String()
			if !strings.Contains(data, `"tools":["alpha"]`) || strings.Contains(data, "input_secret") || hasDeferred(r, "alpha") {
				return model.Response{}, fmt.Errorf("search loaded or leaked schema: %s", data)
			}
			return deferredBatch(deferredCall("load-a", "load_tools", `{"names":["alpha"]}`), deferredCall("hidden", "alpha", `{}`), deferredCall("load-b", "load_tools", `{"names":["beta","beta"]}`)), nil
		case 3:
			results := latestDeferredToolResults(r)
			if results.At(0).HasError() || !results.At(1).HasError() || results.At(2).HasError() || !hasDeferred(r, "alpha") || !hasDeferred(r, "beta") {
				return model.Response{}, fmt.Errorf("batch boundary failed")
			}
			if strings.Contains(results.At(0).Data().String(), "input_secret") {
				return model.Response{}, fmt.Errorf("load duplicated schema")
			}
			return deferredBatch(deferredCall("a", "alpha", `{}`), deferredCall("b", "beta", `{}`)), nil
		case 4, 5:
			if !hasDeferred(r, "alpha") || !hasDeferred(r, "beta") {
				return model.Response{}, fmt.Errorf("loaded state lost")
			}
			return deferredComplete(), nil
		case 6, 7:
			if hasDeferred(r, "alpha") || !hasDeferred(r, "beta") {
				return model.Response{}, fmt.Errorf("update lost loaded selection semantics")
			}
			return deferredComplete(), nil
		default:
			return model.Response{}, fmt.Errorf("extra request")
		}
	})
	a, err := NewSession(t.Context(), &Agent{Parameters: agentctx.AgentParameters{Model: m, MaxConcurrentTools: 1}, Tools: []tool.Tool{tooltest.Search("alpha")}, DeferredTools: []DeferredTool{{Tool: deferredFixture("alpha")}, {Tool: deferredFixture("beta")}}}, SessionConfig{})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(context.Background())
	for range 2 {
		if err := a.Start("lookup"); err != nil {
			t.Fatal(err)
		}
		if _, err := a.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	for _, enabled := range []bool{false, true} {
		handle, err := a.Update(t.Context(), AgentUpdate{Capabilities: capability.Update{Tools: map[string]bool{"alpha": enabled}}})
		if err != nil {
			t.Fatal(err)
		}
		if err = handle.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err = a.Start("after update"); err != nil {
			t.Fatal(err)
		}
		if _, err = a.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if step != 7 {
		t.Fatalf("calls %d", step)
	}
}

func TestDeferredAtomicLoadingAndPolicy(t *testing.T) {
	candidates := []DeferredTool{{Tool: deferredFixture("lookup_00")}, {Tool: deferredFixture("lookup_22")}}
	a, err := NewSession(t.Context(), &Agent{
		Parameters:    agentctx.AgentParameters{Model: deferredModel(func(context.Context, model.Request) (model.Response, error) { return deferredComplete(), nil })},
		Tools:         []tool.Tool{tooltest.Search()},
		DeferredTools: candidates,
		Policy:        capability.Policy{Tools: capability.Rules{Deny: []string{"lookup_22"}}},
	}, SessionConfig{})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(context.Background())
	execute := func(args string) (json.RawMessage, error) {
		value, err := (loadTools{agent: a}).Execute(tool.Context{Context: t.Context()}, json.RawMessage(args))
		return value.Data, err
	}
	if _, err = execute(`{"names":["lookup_00","lookup_22"]}`); err == nil {
		t.Fatal("forbidden load accepted")
	}
	a.commitDeferred(a.baselineDefinition())
	if a.configuration.loadedTools["lookup_00"] {
		t.Fatal("atomic load partially applied")
	}
	if _, err = execute(`{"names":["lookup_00"]}`); err != nil {
		t.Fatal(err)
	}
	a.commitDeferred(a.baselineDefinition())
	next, err := prepareUpdate(t.Context(), a.baselineDefinition(), AgentUpdate{Capabilities: capability.Update{Tools: map[string]bool{"lookup_00": false}}})
	if err != nil {
		t.Fatal(err)
	}
	if a.deferredExposure(next)["lookup_00"] {
		t.Fatal("turn override exposed a disabled tool")
	}
	a.commitDeferred(next)
	if !a.deferredExposure(a.baselineDefinition())["lookup_00"] {
		t.Fatal("turn override erased the baseline load")
	}
	a.mu.Lock()
	a.reconcileDeferredLocked(next)
	a.configuration.baseline = next
	a.mu.Unlock()
	next, err = prepareUpdate(t.Context(), next, AgentUpdate{Capabilities: capability.Update{Tools: map[string]bool{"lookup_00": true}}})
	if err != nil {
		t.Fatal(err)
	}
	if a.deferredExposure(next)["lookup_00"] {
		t.Fatal("reenable restored loaded state")
	}
	a.mu.Lock()
	a.configuration.turnPrepared = next
	a.mu.Unlock()
	if _, err := execute(`{"names":["lookup_00"]}`); err == nil || !strings.Contains(err.Error(), "baseline configuration") {
		t.Fatalf("load of a tool enabled only for this turn returned %v", err)
	}
}

func TestDeferredCatalogSnapshotAndIsolation(t *testing.T) {
	fixture := deferredFixture("alpha").(tooltest.Fixture)
	tools := []DeferredTool{{Tool: fixture}}
	calls := 0
	recipe := &Agent{Tools: []tool.Tool{tooltest.Search()}, DeferredTools: tools, Parameters: agentctx.AgentParameters{Model: deferredModel(func(_ context.Context, r model.Request) (model.Response, error) {
		calls++
		if calls == 1 {
			return deferredBatch(deferredCall("load", "load_tools", `{"names":["alpha"]}`)), nil
		}
		if calls == 2 {
			if !hasDeferred(r, "alpha") {
				return model.Response{}, fmt.Errorf("load lost")
			}
			for _, d := range r.Tools().All() {
				raw, _ := json.Marshal(d.Parameters())
				if strings.Contains(string(raw), "caller_marker") {
					return model.Response{}, fmt.Errorf("schema mutation retained")
				}
			}
		} else if hasDeferred(r, "alpha") {
			return model.Response{}, fmt.Errorf("loaded state shared across sessions")
		}
		return deferredComplete(), nil
	})}}
	a, err := NewSession(t.Context(), recipe, SessionConfig{})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(context.Background())
	b, err := NewSession(t.Context(), recipe, SessionConfig{})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close(context.Background())
	tools[0].Tool = nil
	fixture.Spec.Parameters["properties"].(map[string]any)["caller_marker"] = map[string]any{"type": "string"}
	for _, s := range []*Session{a, b} {
		if err = s.Start("lookup"); err != nil {
			t.Fatal(err)
		}
		if _, err = s.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 3 {
		t.Fatalf("calls %d", calls)
	}
}
func TestDeferredUpdatePreservesUntouchedSelections(t *testing.T) {
	base, err := prepareDefinition(Agent{Tools: []tool.Tool{tooltest.Search(), deferredFixture("immediate")}, DeferredTools: []DeferredTool{{Tool: deferredFixture("hidden")}}, Capabilities: capability.Update{Tools: map[string]bool{"immediate": false, "hidden": false, "load_tools": false}}, Parameters: agentctx.AgentParameters{Model: deferredModel(func(context.Context, model.Request) (model.Response, error) { return deferredComplete(), nil })}}, capability.Policy{})
	if err != nil {
		t.Fatal(err)
	}
	replacement := []tool.Tool{deferredFixture("replacement"), tooltest.Search()}
	for _, patch := range []AgentUpdate{{Tools: &replacement}, {DeferredTools: new([]DeferredTool{{Tool: replacement[0]}})}} {
		next, err := prepareUpdate(t.Context(), base, patch)
		if err != nil {
			t.Fatal(err)
		}
		untouched := "hidden"
		if patch.DeferredTools != nil {
			untouched = "immediate"
		}
		if next.selected.Tools[untouched] || next.selected.Tools["load_tools"] {
			t.Fatal("untouched permissions were reset")
		}
	}
}

func TestDeferredConcurrentLoadsCombine(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var entered atomic.Int32
	gate := make(chan struct{})
	step := 0
	m := deferredModel(func(_ context.Context, r model.Request) (model.Response, error) {
		step++
		if step == 1 {
			return deferredBatch(deferredCall("a", "load_tools", `{"names":["alpha"]}`), deferredCall("b", "load_tools", `{"names":["beta"]}`)), nil
		}
		if step != 2 || !hasDeferred(r, "alpha") || !hasDeferred(r, "beta") {
			return model.Response{}, fmt.Errorf("concurrent load lost exposure")
		}
		return deferredComplete(), nil
	})
	a, err := NewSession(ctx, &Agent{Parameters: agentctx.AgentParameters{Model: m, MaxConcurrentTools: 2}, Tools: []tool.Tool{tooltest.Search()}, DeferredTools: []DeferredTool{{Tool: deferredFixture("alpha")}, {Tool: deferredFixture("beta")}}, Callbacks: AgentCallbacks{BeforeTool: []tool.BeforeCallCallback{func(c tool.CallContext) error {
		if c.ToolName != "load_tools" {
			return nil
		}
		if entered.Add(1) == 2 {
			close(gate)
		}
		select {
		case <-gate:
			return nil
		case <-c.Done():
			return c.Err()
		}
	}}}}, SessionConfig{})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(context.Background())
	if err = a.Start("load both"); err != nil {
		t.Fatal(err)
	}
	if _, err = a.Wait(ctx); err != nil {
		a.Cancel()
		t.Fatal(err)
	}
	if entered.Load() != 2 {
		t.Fatal("did not exercise overlapping calls")
	}
}
func TestDeferredRemovalPreservesDisabledHostControl(t *testing.T) {
	base, err := prepareDefinition(Agent{Tools: []tool.Tool{tooltest.Search()}, DeferredTools: []DeferredTool{{Tool: deferredFixture("alpha")}}, Parameters: agentctx.AgentParameters{Model: deferredModel(func(context.Context, model.Request) (model.Response, error) { return deferredComplete(), nil })}}, capability.Policy{})
	if err != nil {
		t.Fatal(err)
	}
	immediate := []tool.Tool{deferredFixture("load_tools")}
	empty := []DeferredTool{}
	next, err := prepareUpdate(t.Context(), base, AgentUpdate{Tools: &immediate, DeferredTools: &empty, Capabilities: capability.Update{Tools: map[string]bool{"load_tools": false}}})
	if err != nil {
		t.Fatal(err)
	}
	if next.selected.Tools["load_tools"] {
		t.Fatal("host control explicitly disabled but enabled by deferred cleanup")
	}
}

func TestDeferredCancellationAdmissionBoundary(t *testing.T) {
	for _, accepted := range []bool{false, true} {
		t.Run(fmt.Sprint(accepted), func(t *testing.T) {
			var session *Session
			cancelTask := func() { tasks := runSlot(session); tasks[len(tasks)-1].Cancel() }
			calls := 0
			m := deferredModel(func(_ context.Context, r model.Request) (model.Response, error) {
				calls++
				if calls == 1 {
					return deferredBatch(deferredCall("load", "load_tools", `{"names":["alpha"]}`)), nil
				}
				if calls != 2 || hasDeferred(r, "alpha") != accepted {
					return model.Response{}, fmt.Errorf("cancellation admission state changed")
				}
				return deferredComplete(), nil
			})
			callbacks := AgentCallbacks{}
			if accepted {
				callbacks.AfterTool = []tool.AfterCallCallback{func(c tool.CallResultContext) {
					if c.ToolName == "load_tools" && c.Err == nil {
						cancelTask()
					}
				}}
			} else {
				callbacks.BeforeTool = []tool.BeforeCallCallback{func(c tool.CallContext) error {
					if c.ToolName == "load_tools" {
						cancelTask()
					}
					return nil
				}}
			}
			var err error
			session, err = NewSession(t.Context(), &Agent{Parameters: agentctx.AgentParameters{Model: m}, Callbacks: callbacks, Tools: []tool.Tool{tooltest.Search()}, DeferredTools: []DeferredTool{{Tool: deferredFixture("alpha")}}}, SessionConfig{})
			if err != nil {
				t.Fatal(err)
			}
			defer session.Close(context.Background())
			if err = session.Start("load and cancel"); err != nil {
				t.Fatal(err)
			}
			_, _ = session.Wait(t.Context())
			if calls != 1 {
				t.Fatalf("canceled task continued inference: %d", calls)
			}
			if err = session.Start("follow up"); err != nil {
				t.Fatal(err)
			}
			if _, err = session.Wait(t.Context()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRevokedScriptDispatcherIsUnavailableToDiscoveryAndBridge(t *testing.T) {
	modelClient := deferredModel(func(_ context.Context, _ model.Request) (model.Response, error) {
		return deferredComplete(), nil
	})
	compiled := skill.Definition{Name: "compiled", Description: "Compiled", Instructions: "Instructions", Scripts: []tool.Tool{deferredFixture("check")}}
	a, err := NewSession(t.Context(), &Agent{
		Parameters:    agentctx.AgentParameters{Model: modelClient},
		Tools:         []tool.Tool{tooltest.Search()},
		DeferredTools: []DeferredTool{{Tool: skill.Dispatcher{}}, {Tool: deferredFixture("other")}},
		Skills:        []skill.Definition{compiled},
	}, SessionConfig{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close(context.Background()) })
	if !a.baselineDefinition().selected.Tools[skill.RunSkillScriptName] {
		t.Fatal("assigned dispatcher was not selected")
	}
	h, err := a.Update(t.Context(), AgentUpdate{Skills: new([]skill.Definition)})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if a.baselineDefinition().selected.Tools[skill.RunSkillScriptName] {
		t.Fatal("revoked dispatcher remained selected")
	}
	catalog, err := skill.NewCatalog([]skill.Definition{compiled})
	if err != nil {
		t.Fatal(err)
	}
	registry, err := tool.NewRegistry([]tool.Tool{catalog.LoadTool(), skill.Dispatcher{Catalog: catalog}})
	if err != nil {
		t.Fatal(err)
	}
	for _, call := range []model.ToolCall{
		deferredCall("load-revoked", skill.LoadSkillName, `{"name":"compiled"}`),
		deferredCall("run-revoked", skill.RunSkillScriptName, `{"skill":"compiled","script":"check","arguments":{}}`),
	} {
		if _, err := a.invokeBridgeTool(t.Context(), a.baselineDefinition(), "", registry, call); err == nil || !strings.Contains(err.Error(), "not permitted") {
			t.Fatalf("bridge accepted revoked %s: %v", call.Name(), err)
		}
	}
}

func TestLoadToolsAcceptsImmediateNamesAndKeepsMixedFailuresAtomic(t *testing.T) {
	var executed atomic.Int32
	implementation := func(name string) tool.Tool {
		return tooltest.Fixture{Spec: tool.Definition{Name: name, Description: name, Parameters: map[string]any{"type": "object"}, OutputSchema: map[string]any{"type": "object"}}, Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) {
			executed.Add(1)
			return json.RawMessage(`{}`), nil
		}}
	}
	rounds := 0
	m := deferredModel(func(_ context.Context, r model.Request) (model.Response, error) {
		rounds++
		if !hasDeferred(r, "immediate") || hasDeferred(r, "beta") {
			return model.Response{}, fmt.Errorf("immediate or failed deferred exposure changed on round %d", rounds)
		}
		if rounds > 1 && !hasDeferred(r, "alpha") {
			return model.Response{}, fmt.Errorf("successful deferred load lost on round %d", rounds)
		}
		if rounds <= 4 && executed.Load() != 0 {
			return model.Response{}, fmt.Errorf("loading invoked business tool")
		}
		switch rounds {
		case 1:
			if hasDeferred(r, "alpha") {
				return model.Response{}, fmt.Errorf("deferred tool initially exposed")
			}
			return deferredBatch(deferredCall("mixed", "load_tools", `{"names":["immediate","alpha","immediate"]}`)), nil
		case 2:
			if latestDeferredToolResult(r).HasError() {
				return model.Response{}, fmt.Errorf("mixed immediate/deferred load rejected")
			}
			return deferredBatch(deferredCall("invalid", "load_tools", `{"names":["immediate","beta","unknown"]}`)), nil
		case 3:
			if !latestDeferredToolResult(r).HasError() {
				return model.Response{}, fmt.Errorf("mixed unknown load accepted")
			}
			return deferredBatch(deferredCall("idempotent", "load_tools", `{"names":["immediate"]}`)), nil
		case 4:
			if latestDeferredToolResult(r).HasError() {
				return model.Response{}, fmt.Errorf("immediate idempotent load rejected")
			}
			return deferredBatch(deferredCall("invoke-i", "immediate", `{}`), deferredCall("invoke-a", "alpha", `{}`)), nil
		case 5:
			return deferredComplete(), nil
		default:
			return model.Response{}, fmt.Errorf("unexpected model request %d", rounds)
		}
	})
	session, err := NewSession(t.Context(), &Agent{Parameters: agentctx.AgentParameters{Model: m}, Tools: []tool.Tool{tooltest.Search(), implementation("immediate")}, DeferredTools: []DeferredTool{{Tool: implementation("alpha")}, {Tool: implementation("beta")}}}, SessionConfig{WorkingDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close(context.Background()) })
	if err := session.Start("mixed loading"); err != nil {
		t.Fatal(err)
	}
	if _, err := session.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if rounds != 5 || executed.Load() != 2 {
		t.Fatalf("model requests=%d business executions=%d", rounds, executed.Load())
	}
}
