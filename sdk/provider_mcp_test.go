package sdk

import (
	"context"
	"reflect"
	"testing"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/capability"
	"github.com/tfukaza/zenloop/sdk/model"
)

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
