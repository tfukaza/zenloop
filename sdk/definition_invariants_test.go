package sdk

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/capability"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"
)

// Graph aliasing and inactive descendant snapshots are not exposed by public
// inspection, which deliberately returns only direct-child names/descriptions.
func TestPreparedDefinitionGraphOwnership(t *testing.T) {
	recipe := func(name string) *Agent {
		return &Agent{Name: name, Description: "Description of " + name, Parameters: agentctx.AgentParameters{Model: transcriptModel{}}}
	}
	root, left, right, leaf := recipe("root"), recipe("left"), recipe("right"), recipe("leaf")
	originalSchema := tool.Definition{Name: "original", Parameters: map[string]any{"type": "object"}, OutputSchema: tool.TextSchema()}
	tools := []tool.Tool{tooltest.Fixture{Spec: originalSchema}}
	skills := []skill.Definition{{Name: "example", Description: "Original skill", Path: "missing/SKILL.md"}}
	leaf.Parameters.SystemPrompt = "original guidance"
	leaf.Tools = tools
	leaf.Skills = skills
	leaf.Callbacks.SystemPrompt = func(PromptContext) (string, error) { return "original callback", nil }
	root.Subagents = []*Agent{root, left, right}
	left.Subagents = []*Agent{leaf}
	right.Subagents = []*Agent{leaf}
	leaf.Subagents = []*Agent{root}
	dir := t.TempDir()
	session, err := NewSession(t.Context(), root, SessionConfig{WorkingDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close(context.Background()) })
	frozen := session.configuration.baseline
	shared := frozen.subagents[1].subagents[0]
	if frozen.subagents[0] != frozen || frozen.subagents[2].subagents[0] != shared || shared.subagents[0] != frozen {
		t.Fatal("cycle/shared identity changed")
	}
	root.Subagents[1] = nil
	left.Subagents[0] = nil
	leaf.Name = "changed"
	leaf.Description = "changed"
	leaf.Parameters = agentctx.AgentParameters{}
	leaf.Callbacks = AgentCallbacks{}
	leaf.Subagents[0] = nil
	tools[0] = tooltest.Fixture{Spec: tool.Definition{Name: "changed", Parameters: map[string]any{"type": "object"}, OutputSchema: tool.TextSchema()}}
	originalSchema.Parameters["type"] = "string"
	skills[0] = skill.Definition{}
	if shared.name != "leaf" || shared.description != "Description of leaf" || shared.parameters.Model == nil || shared.parameters.SystemPrompt != "original guidance" || shared.parameters.MaxModelCalls != 32 || shared.subagents[0] != frozen {
		t.Fatal("source edits changed prepared descendant")
	}
	text, err := shared.callbacks.SystemPrompt(PromptContext{})
	if err != nil || text != "original callback" {
		t.Fatalf("callback changed: %q, %v", text, err)
	}
	definitions := shared.tools.Definitions()

	if len(definitions) != 2 || definitions[0].Name != "original" || definitions[0].Parameters["type"] != "object" || definitions[1].Name != "load_skill" || shared.skills[0].Description != "Original skill" {
		t.Fatalf("prepared bindings changed: %+v", definitions)
	}
	if _, ok := shared.tools.Lookup("original"); !ok {
		t.Fatal("source tool selection leaked")
	}
	loader, _ := shared.tools.Lookup("load_skill")
	if err := os.Mkdir(filepath.Join(dir, "missing"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "missing", "SKILL.md"), []byte("ORIGINAL SKILL FILE"), 0600); err != nil {
		t.Fatal(err)
	}
	loaded, err := loader.Execute(tool.Context{Context: t.Context(), Files: session.runtime.files}, json.RawMessage(`{"name":"example"}`))
	if err != nil || !strings.Contains(string(loaded.Data), "ORIGINAL SKILL FILE") {
		t.Fatalf("source skill selection leaked: %v, %v", loaded, err)
	}
}

type providerMCPTestModel struct{ deferredModel }

func (providerMCPTestModel) ToolHooks() model.ToolHooks {
	return model.ToolHooks{
		HostedDeferredSearch: func() bool { return true },
		ValidateProviderMCP:  func([]model.ProviderMCP) error { return nil },
	}
}

func TestProviderMCPAssignmentAndPolicy(t *testing.T) {
	for _, tc := range []struct {
		name  string
		tools []string
		deny  []string
		want  []string
		fail  bool
	}{
		{name: "whole server"},
		{name: "restricted whole server", deny: []string{"mcp/issues/delete"}, fail: true},
		{name: "filtered tools", tools: []string{"read", "delete"}, deny: []string{"mcp/issues/delete"}, want: []string{"read"}},
		{name: "empty list", tools: []string{}, want: []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := providerMCPTestModel{func(_ context.Context, req model.Request) (model.Response, error) {
				if tc.tools != nil && len(tc.want) == 0 {
					if req.ProviderMCP().Len() != 0 {
						t.Error("empty allowlist exposed server")
					}
				} else if req.ProviderMCP().Len() != 1 || !reflect.DeepEqual(req.ProviderMCP().At(0).AllowedTools, tc.want) {
					t.Errorf("unexpected provider MCP configuration: %v", req.ProviderMCP())
				}
				if req.Tools().Len() != 0 {
					t.Error("provider MCP became a local tool")
				}
				return deferredComplete(), nil
			}}
			s, err := NewSession(t.Context(), &Agent{
				Parameters: agentctx.AgentParameters{Model: m},
				Policy:     capability.Policy{Tools: capability.Rules{Deny: tc.deny}},
				MCPServers: []MCPServer{{Name: "issues", URL: "https://mcp.example.test", AllowedTools: tc.tools}},
			}, SessionConfig{})
			if tc.fail {
				if err == nil {
					t.Fatal("whole server bypassed policy")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Close(context.Background()) })
			if err := s.Start("Check issues"); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Wait(t.Context()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestProviderMCPContinuationPreservesReplay(t *testing.T) {
	calls := 0
	m := providerMCPTestModel{func(_ context.Context, req model.Request) (model.Response, error) {
		calls++
		if calls == 1 {
			replay := model.NewReplay("fake", "deferred-test", "", []model.JSON{model.NewJSON([]byte(`{"type":"mcp_call","id":"tool1"}`))})
			return model.Response{StopReason: model.Continue, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Replay: replay})}, nil
		}
		found := false
		for _, msg := range req.Messages().All() {
			found = found || !msg.Replay().Empty()
		}
		if !found {
			t.Error("provider result lost before continuation")
		}
		return deferredComplete(), nil
	}}
	s, err := NewSession(t.Context(), &Agent{
		Parameters: agentctx.AgentParameters{Model: m},
		MCPServers: []MCPServer{{Name: "issues", URL: "https://mcp.example.test", Direct: true}},
	}, SessionConfig{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	if err := s.Start("Check issues"); err != nil {
		t.Fatal(err)
	}
	result, err := s.Wait(t.Context())
	if err != nil || result.ModelCalls != 2 || result.ToolCalls != 0 {
		t.Fatalf("unexpected continued result: %+v, %v", result, err)
	}
}

type providerMCPInlineTestModel struct{ providerMCPTestModel }

func (providerMCPInlineTestModel) ToolLoadingCapabilities() model.ToolLoadingCapabilities {
	return model.ToolLoadingCapabilities{InlineUpdates: true}
}

func TestProviderMCPBindingIncludesReplayProtocol(t *testing.T) {
	baseModel := providerMCPTestModel{func(context.Context, model.Request) (model.Response, error) {
		return deferredComplete(), nil
	}}
	makeDefinition := func(m model.Model) *preparedDefinition {
		t.Helper()
		d, err := prepareDefinition(Agent{
			Parameters: agentctx.AgentParameters{Model: m},
			MCPServers: []MCPServer{{Name: "issues", URL: "https://mcp.example.test", Direct: true}},
		}, capability.Policy{})
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	base := makeDefinition(baseModel)
	next := makeDefinition(providerMCPInlineTestModel{baseModel})
	if validateProviderMCPUpdate(base, next) == nil {
		t.Fatal("accepted a replay protocol change under the same model ID")
	}
	if base.checkpointDigest() == next.checkpointDigest() {
		t.Fatal("checkpoint digest missed replay protocol change")
	}
}
