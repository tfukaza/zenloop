package code_test

import (
	"context"
	"encoding/json"
	agentrecipe "github.com/tfukaza/zenloop/sdk/recipe"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/tool"
)

type hiddenCatalogTool struct{}

func (hiddenCatalogTool) Definition() tool.Definition {
	return tool.Definition{OutputSchema: map[string]any{"type": "object"}, Name: "hidden", Description: "Private catalog fixture", Parameters: map[string]any{"type": "object", "properties": map[string]any{"private_marker": map[string]any{"type": "string"}}}}
}
func (t hiddenCatalogTool) Execute(ctx tool.Context, raw json.RawMessage) (tool.Result, error) {
	data, err := t.executeObject(ctx, raw)
	return tool.Result{Data: data}, err
}
func (hiddenCatalogTool) executeObject(tool.Context, json.RawMessage) (json.RawMessage, error) {
	return json.RawMessage(`{"ok":true}`), nil
}

func TestDeferredConfigSnapshotsAndSelections(t *testing.T) {
	base := code.DefaultAgentConfig()
	base.DeferredTools = []string{"hidden"}
	resolved, err := code.ResolveAgentConfig(base)
	if err != nil {
		t.Fatal(err)
	}
	base.DeferredTools[0] = "changed"
	if !reflect.DeepEqual(resolved.DeferredTools, []string{"hidden"}) {
		t.Fatal("deferred config aliases source")
	}
	empty := []string{}
	resolved, err = code.ResolveAgentConfig(resolved, agentrecipe.AgentConfigUpdate{DeferredTools: &empty})
	if err != nil || len(resolved.DeferredTools) != 0 {
		t.Fatalf("explicit clear: %v %v", resolved.DeferredTools, err)
	}
	for _, names := range [][]string{{"read"}, {"hidden", "hidden"}, {""}} {
		_, err = code.ResolveAgentConfig(code.DefaultAgentConfig(), agentrecipe.AgentConfigUpdate{DeferredTools: &names})
		if err == nil {
			t.Fatalf("invalid deferred selection accepted: %v", names)
		}
	}
	if len(code.DefaultAgentConfig().DeferredTools) != 0 {
		t.Fatal("defaults defer tools")
	}
}

func TestDeferredBindingAndAtomicClassificationUpdates(t *testing.T) {
	m := &apiModel{}
	setup, err := code.BindSession(t.Context(), code.Config{Root: agentrecipe.AgentConfigUpdate{Tools: new([]string{"write"}), DeferredTools: new([]string{"hidden"}), Compaction: agentrecipe.CompactionOverrides{Enabled: new(false)}, Execution: map[string]agentrecipe.ExecutionOverrides{"hidden": {Timeout: new(time.Second)}}}}, code.Bindings{WorkingDir: t.TempDir(), Model: m, Tools: []tool.Tool{hiddenCatalogTool{}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(setup.Root.DeferredTools) != 1 || tool.Execution(setup.Root.DeferredTools[0]).Timeout != time.Second {
		t.Fatal("deferred binding or execution policy missing")
	}
	s, err := sdk.NewSession(t.Context(), setup.Root, setup.Config)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(context.Background())
	check := func(hidden bool) {
		t.Helper()
		if err := s.Start("Inspect"); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, d := range m.request.Tools().All() {
			names = append(names, d.Name())
		}
		if slices.Contains(names, "hidden") != hidden {
			t.Fatalf("native tools %v hidden=%v", names, hidden)
		}
		if !hidden && strings.Contains(m.request.SystemPrompt(), "private_marker") {
			t.Fatal("deferred schema leaked into prompt")
		}
	}
	apply := func(patch agentrecipe.AgentConfigUpdate) {
		t.Helper()
		op, err := code.ApplyAgentConfig(t.Context(), s, patch, code.Bindings{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = op.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	check(false)
	apply(agentrecipe.AgentConfigUpdate{Tools: new([]string{"write", "hidden"}), DeferredTools: new([]string{})})
	check(true)
	apply(agentrecipe.AgentConfigUpdate{Tools: new([]string{"write"}), DeferredTools: new([]string{"hidden"})})
	check(false)
	if _, err = code.ApplyAgentConfig(t.Context(), s, agentrecipe.AgentConfigUpdate{Tools: new([]string{"hidden"}), DeferredTools: new([]string{"hidden"})}, code.Bindings{}); err == nil {
		t.Fatal("overlap accepted")
	}
	check(false)
	apply(agentrecipe.AgentConfigUpdate{DeferredTools: new([]string{"hidden"}), Capabilities: sdk.CapabilityUpdate{Tools: map[string]bool{"hidden": false, "load_tools": false, "search_tools": false}}})
	for _, name := range []string{"hidden", "load_tools", "search_tools"} {
		if s.Capabilities().Tools[name] {
			t.Fatalf("explicit disabling of %s lost during selection patch", name)
		}
	}
	check(false)
	apply(agentrecipe.AgentConfigUpdate{DeferredTools: new([]string{})})
	if s.Capabilities().Tools["hidden"] {
		t.Fatal("clear did not disable access")
	}
	if _, err = code.ApplyAgentConfig(t.Context(), s, agentrecipe.AgentConfigUpdate{DeferredTools: new([]string{"unknown"})}, code.Bindings{}); err == nil {
		t.Fatal("unknown deferred tool accepted")
	}
}
