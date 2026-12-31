package code_test

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/code"
	agentrecipe "github.com/tfukaza/zenloop/code/recipe"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/capability"
	mcpcatalog "github.com/tfukaza/zenloop/sdk/mcp/catalog"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"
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
	base.DeferredTools = []agentrecipe.DeferredTool{{Name: "hidden", Mode: "suggested"}}
	resolved, err := code.ResolveAgentConfig(base)
	if err != nil {
		t.Fatal(err)
	}
	base.DeferredTools[0].Name = "changed"
	if !reflect.DeepEqual(resolved.DeferredTools, []agentrecipe.DeferredTool{{Name: "hidden", Mode: "suggested"}}) {
		t.Fatal("deferred config aliases source")
	}
	empty := []agentrecipe.DeferredTool{}
	resolved, err = code.ResolveAgentConfig(resolved, agentrecipe.AgentConfigUpdate{DeferredTools: &empty})
	if err != nil || len(resolved.DeferredTools) != 0 {
		t.Fatalf("explicit clear: %v %v", resolved.DeferredTools, err)
	}
	for _, names := range [][]agentrecipe.DeferredTool{{{Name: "read"}}, {{Name: "hidden"}, {Name: "hidden"}}, {{Name: ""}}, {{Name: "other", Mode: "wrong"}}} {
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
	setup, err := code.BindSession(t.Context(), code.Config{Root: agentrecipe.AgentConfigUpdate{Tools: new([]string{"write", "tool_search"}), DeferredTools: new([]agentrecipe.DeferredTool{{Name: "hidden"}}), Compaction: agentrecipe.CompactionOverrides{Enabled: new(false)}, Execution: map[string]agentrecipe.ExecutionOverrides{"hidden": {Timeout: new(time.Second)}}}}, code.Bindings{WorkingDir: t.TempDir(), Model: m, Tools: []tool.Tool{hiddenCatalogTool{}, tooltest.Search("hidden")}})
	if err != nil {
		t.Fatal(err)
	}
	if len(setup.Root.DeferredTools) != 1 || tool.Execution(setup.Root.DeferredTools[0].Tool).Timeout != time.Second {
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
		if err = op.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	check(false)
	apply(agentrecipe.AgentConfigUpdate{Tools: new([]string{"write", "hidden", "tool_search"}), DeferredTools: new([]agentrecipe.DeferredTool{})})
	check(true)
	apply(agentrecipe.AgentConfigUpdate{Tools: new([]string{"write", "tool_search"}), DeferredTools: new([]agentrecipe.DeferredTool{{Name: "hidden"}})})
	check(false)
	if _, err = code.ApplyAgentConfig(t.Context(), s, agentrecipe.AgentConfigUpdate{Tools: new([]string{"hidden"}), DeferredTools: new([]agentrecipe.DeferredTool{{Name: "hidden"}})}, code.Bindings{}); err == nil {
		t.Fatal("overlap accepted")
	}
	check(false)
	apply(agentrecipe.AgentConfigUpdate{DeferredTools: new([]agentrecipe.DeferredTool{{Name: "hidden"}}), Capabilities: capability.Update{Tools: map[string]bool{"hidden": false, "load_tools": false}}})
	for _, name := range []string{"hidden", "load_tools"} {
		if s.Capabilities().Tools[name] {
			t.Fatalf("explicit disabling of %s lost during selection patch", name)
		}
	}
	check(false)
	apply(agentrecipe.AgentConfigUpdate{DeferredTools: new([]agentrecipe.DeferredTool{})})
	if s.Capabilities().Tools["hidden"] {
		t.Fatal("clear did not disable access")
	}
	if _, err = code.ApplyAgentConfig(t.Context(), s, agentrecipe.AgentConfigUpdate{DeferredTools: new([]agentrecipe.DeferredTool{{Name: "unknown"}})}, code.Bindings{}); err == nil {
		t.Fatal("unknown deferred tool accepted")
	}
}

func TestImagesDefaultToolSelection(t *testing.T) {
	for _, tc := range []struct {
		name    string
		enabled bool
		tools   *[]string
		want    bool
	}{{"off", false, nil, false}, {"on", true, nil, true}, {"explicit", true, new([]string{"read"}), false}} {
		t.Run(tc.name, func(t *testing.T) {
			setup, err := code.BindSession(t.Context(), code.Config{Root: agentrecipe.AgentConfigUpdate{Images: &tc.enabled, Tools: tc.tools, Compaction: agentrecipe.CompactionOverrides{Enabled: new(false)}}}, code.Bindings{WorkingDir: t.TempDir(), Model: &apiModel{}})
			if err != nil {
				t.Fatal(err)
			}
			if setup.Root.Parameters.Images != tc.enabled || setup.Root.Capabilities.Tools["view_image"] != tc.want {
				t.Fatalf("images=%v view_image=%v", setup.Root.Parameters.Images, setup.Root.Capabilities.Tools["view_image"])
			}
		})
	}
}

func TestImagesDefaultSelectionTracksRuntimeToggle(t *testing.T) {
	setup, err := code.BindSession(t.Context(), code.Config{Root: agentrecipe.AgentConfigUpdate{Execution: map[string]agentrecipe.ExecutionOverrides{"view_image": {Timeout: new(3 * time.Second)}}, Compaction: agentrecipe.CompactionOverrides{Enabled: new(false)}}}, code.Bindings{WorkingDir: t.TempDir(), Model: &apiModel{}})
	if err != nil {
		t.Fatal(err)
	}
	s, err := sdk.NewSession(t.Context(), setup.Root, setup.Config)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(context.Background())
	for _, enabled := range []bool{true, false, true} {
		op, err := code.ApplyAgentConfig(t.Context(), s, agentrecipe.AgentConfigUpdate{Images: &enabled}, code.Bindings{})
		if err != nil {
			t.Fatal(err)
		}
		if err = op.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
		if s.Capabilities().Tools["view_image"] != enabled {
			t.Fatalf("enabled=%v capability=%v", enabled, s.Capabilities().Tools["view_image"])
		}
	}
	op, err := code.ApplyAgentConfig(t.Context(), s, agentrecipe.AgentConfigUpdate{Capabilities: capability.Update{Tools: map[string]bool{"view_image": false}}}, code.Bindings{})
	if err != nil {
		t.Fatal(err)
	}
	if err = op.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, registered := range s.Definition().Tools {
		if registered.Definition().Name == "view_image" && tool.Execution(registered).Timeout != 3*time.Second {
			t.Fatal("image execution timeout lost after capability update")
		}
	}
	for _, enabled := range []bool{false, true} {
		op, err := code.ApplyAgentConfig(t.Context(), s, agentrecipe.AgentConfigUpdate{Images: &enabled}, code.Bindings{})
		if err != nil {
			t.Fatal(err)
		}
		if err = op.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
		if s.Capabilities().Tools["view_image"] {
			t.Fatal("explicit capability denial lost after image toggle")
		}
	}

}

type mcpCatalog struct{}

type mcpCatalogTool struct{ hiddenCatalogTool }

func (mcpCatalogTool) Source() string { return "fixture" }

func (mcpCatalog) Server(name string) (mcpcatalog.Server, bool) {
	return mcpcatalog.Server{Name: "fixture", Description: "Fixture service", Tools: []mcpcatalog.Tool{{Name: "lookup", Tool: mcpCatalogTool{}}}}, name == "fixture"
}
func TestMCPRequiresExplicitConnectedCatalog(t *testing.T) {
	_, err := code.BindSession(t.Context(), code.Config{MCP: code.MCPConfig{Servers: map[string]code.MCPServerConfig{"fixture": {Command: "python"}}}}, code.Bindings{})
	if err == nil || !strings.Contains(err.Error(), "connected catalog") {
		t.Fatalf("unexpected error: %v", err)
	}
}

type mcpSelectionModel func(model.Request) error

func (mcpSelectionModel) ModelID() string { return "mcp-selection" }
func (m mcpSelectionModel) Generate(_ context.Context, r model.Request) (model.Response, error) {
	if err := m(r); err != nil {
		return model.Response{}, err
	}
	return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"}), StopReason: model.Complete}, nil
}

func TestMCPClientDiscoveryRequiresEnabledSearch(t *testing.T) {
	for _, disableSearch := range []bool{false, true} {
		t.Run(map[bool]string{false: "selected", true: "search disabled"}[disableSearch], func(t *testing.T) {
			modelCalls := 0
			m := mcpSelectionModel(func(r model.Request) error {
				modelCalls++
				names := map[string]bool{}
				for _, definition := range r.Tools().All() {
					names[definition.Name()] = true
				}
				if names["hidden"] || !names["load_tools"] || !names["tool_search"] {
					return fmt.Errorf("conditional selectors exposed wrong tools: %v", names)
				}
				if len(names) != 2 {
					return fmt.Errorf("unexpected immediate tools: %v", names)
				}
				return nil
			})
			root := agentrecipe.AgentConfigUpdate{MCPServers: new([]agentrecipe.MCPServer{{Name: "fixture"}}), Tools: new([]string{"tool_search", "load_tools"}), Compaction: agentrecipe.CompactionOverrides{Enabled: new(false)}}
			if disableSearch {
				root.Capabilities.Tools = map[string]bool{"tool_search": false}
			}
			setup, err := code.BindSession(t.Context(), code.Config{Root: root}, code.Bindings{Model: m, WorkingDir: t.TempDir(), MCP: mcpCatalog{}, Tools: []tool.Tool{tooltest.Search("hidden")}})
			if err != nil {
				t.Fatal(err)
			}
			session, err := sdk.NewSession(t.Context(), setup.Root, setup.Config)
			if disableSearch {
				if err == nil || !strings.Contains(err.Error(), "tool_search must be enabled") {
					t.Fatalf("disabled search returned %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = session.Close(context.Background()) })
			if err := session.Start("discover"); err != nil {
				t.Fatal(err)
			}
			if _, err := session.Wait(t.Context()); err != nil {
				t.Fatal(err)
			}
			if modelCalls != 1 {
				t.Fatalf("model calls=%d", modelCalls)
			}
		})
	}
}

type mcpExposureModel struct {
	hosted bool
	run    func(model.Request) (model.Response, error)
}

func (mcpExposureModel) ModelID() string { return "mcp-exposure" }

func (m mcpExposureModel) ToolHooks() model.ToolHooks {
	return model.ToolHooks{HostedDeferredSearch: func() bool { return m.hosted }}
}

func (m mcpExposureModel) Generate(_ context.Context, req model.Request) (model.Response, error) {
	return m.run(req)
}

func TestMCPToolExposureFollowsModelDiscovery(t *testing.T) {
	for _, hosted := range []bool{false, true} {
		for _, mode := range []string{"direct", "default", "denied", "unattached", "empty"} {
			t.Run(fmt.Sprintf("hosted=%t/%s", hosted, mode), func(t *testing.T) {
				const name = "hidden"
				root := agentrecipe.AgentConfigUpdate{
					Tools:      new([]string{}),
					Compaction: agentrecipe.CompactionOverrides{Enabled: new(false)},
				}
				attachment := agentrecipe.MCPServer{Name: "fixture"}
				switch mode {
				case "direct":
					attachment.Exposure = "direct"
				case "denied":
					root.Capabilities.Tools = map[string]bool{name: false}
				case "empty":
					attachment.AllowedTools = new([]string{})
				default:
					attachment.AllowedTools = new([]string{"lookup"})
				}
				if mode != "unattached" {
					root.MCPServers = new([]agentrecipe.MCPServer{attachment})
				}
				available := mode != "denied" && mode != "unattached" && mode != "empty"
				calls := 0
				m := mcpExposureModel{hosted: hosted, run: func(req model.Request) (model.Response, error) {
					calls++
					if calls == 1 {
						visible, deferred := false, false
						for _, def := range req.Tools().All() {
							if def.Name() == name {
								visible, deferred = true, def.Deferred()
								if !strings.Contains(def.Parameters().String(), "private_marker") {
									return model.Response{}, fmt.Errorf("missing schema for %s", mode)
								}
							}
						}
						prompt := req.SystemPrompt()
						wantSuggestion := false
						if strings.Contains(prompt, "Suggested tool: "+name+".") != wantSuggestion ||
							strings.Contains(prompt, "private_marker") {
							return model.Response{}, fmt.Errorf("incorrect prompt exposure for %s", mode)
						}
						if visible != (available && (hosted || mode == "direct")) ||
							deferred != (hosted && mode != "direct" && available) ||
							strings.Contains(prompt, "Private catalog fixture") != wantSuggestion {
							return model.Response{}, fmt.Errorf("incorrect startup exposure for %s", mode)
						}
					}
					complete := model.Response{StopReason: model.Complete, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"})}
					if !available {
						return complete, nil
					}
					needsLoad := !hosted && mode != "direct"
					toolName, args := name, `{}`
					if calls == 1 && needsLoad {
						toolName, args = "load_tools", `{"names":["hidden"]}`
					}
					if calls > 1 {
						var result model.ToolResult
						for _, msg := range req.Messages().All() {
							for _, r := range msg.ToolResults().All() {
								result = r
							}
						}
						if result.Name() == name && !result.HasError() {
							return complete, nil
						}
						if calls != 2 || !needsLoad || result.Name() != "load_tools" || result.HasError() {
							return model.Response{}, fmt.Errorf("unexpected MCP execution result: %v", result)
						}
					}
					response := model.Response{StopReason: model.ToolCalls, Message: model.NewMessage(model.MessageInput{
						Role: model.Assistant,
						ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{
							ID: fmt.Sprint(calls), Name: toolName, Arguments: json.RawMessage(args),
						})},
					})}
					if hosted && mode != "direct" {
						response.LoadedTools = []string{name}
					}
					return response, nil
				}}
				bindings := code.Bindings{Model: m, WorkingDir: t.TempDir(), MCP: mcpCatalog{}}
				if !hosted && mode == "default" {
					root.Tools = new([]string{"tool_search"})
					bindings.Tools = []tool.Tool{tooltest.Search("hidden")}
				}
				setup, err := code.BindSession(t.Context(), code.Config{Root: root}, bindings)
				if err != nil {
					t.Fatal(err)
				}
				session, err := sdk.NewSession(t.Context(), setup.Root, setup.Config)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = session.Close(context.Background()) })
				if err := session.Start("use the fixture"); err != nil {
					t.Fatal(err)
				}
				if _, err := session.Wait(t.Context()); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

func TestManagedMCPCredentialConfig(t *testing.T) {
	const gateway = "https://gateway.example.test/tools"
	for _, test := range []struct {
		name   string
		server code.MCPServerConfig
	}{
		{"missing variable", code.MCPServerConfig{URL: gateway, Credential: &code.MCPCredential{Source: "env"}}},
		{"invalid variable", code.MCPServerConfig{URL: gateway, Credential: &code.MCPCredential{Source: "env", Variable: "not a variable"}}},
		{"unsupported source", code.MCPServerConfig{URL: gateway, Credential: &code.MCPCredential{Source: "none"}}},
		{"mixed static credential", code.MCPServerConfig{URL: gateway, Headers: map[string]string{"authorization": "static"}, Credential: &code.MCPCredential{Source: "keychain"}}},
		{"stdio", code.MCPServerConfig{Command: "fixture", Credential: &code.MCPCredential{Source: "keychain"}}},
		{"unsecured endpoint", code.MCPServerConfig{URL: "http://gateway.example.test/tools", Credential: &code.MCPCredential{Source: "keychain"}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, _, err := test.server.CredentialBinding("issues"); err == nil {
				t.Fatal("managed authentication configuration accepted")
			}
		})
	}
}
