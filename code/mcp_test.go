package code_test

import (
	"context"
	"fmt"
	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/model"
	agentrecipe "github.com/tfukaza/zenloop/sdk/recipe"
	"github.com/tfukaza/zenloop/sdk/tool"
	"strings"
	"testing"
)

type mcpCatalog struct{}

func (mcpCatalog) Tools() []tool.Tool { return []tool.Tool{hiddenCatalogTool{}} }
func (mcpCatalog) Descriptions() map[string]string {
	return map[string]string{"fixture": "Fixture service"}
}
func TestMCPCatalogDefaultsToDeferredAndExplicitSelectionIsImmediate(t *testing.T) {
	for _, immediate := range []bool{false, true} {
		root := agentrecipe.AgentConfigUpdate{Compaction: agentrecipe.CompactionOverrides{Enabled: new(false)}}
		if immediate {
			root.Tools = new([]string{"hidden"})
		}
		setup, err := code.BindSession(t.Context(), code.Config{Root: root}, code.Bindings{Model: &apiModel{}, WorkingDir: t.TempDir(), MCP: mcpCatalog{}})
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, v := range setup.Root.DeferredTools {
			if v.Definition().Name == "hidden" {
				found = true
			}
		}
		if found == immediate {
			t.Fatalf("deferred=%v immediate=%v", found, immediate)
		}
		if !setup.Root.Capabilities.Tools["hidden"] {
			t.Fatal("unloaded MCP tool was disabled")
		}
	}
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

func TestMCPExplicitConditionalDiscoverySelectorsConstructAndRespectDisable(t *testing.T) {
	for _, disableSearch := range []bool{false, true} {
		t.Run(map[bool]string{false: "selected", true: "search disabled"}[disableSearch], func(t *testing.T) {
			modelCalls := 0
			m := mcpSelectionModel(func(r model.Request) error {
				modelCalls++
				names := map[string]bool{}
				for _, definition := range r.Tools().All() {
					names[definition.Name()] = true
				}
				if names["hidden"] || !names["load_tools"] || names["search_tools"] == disableSearch {
					return fmt.Errorf("conditional selectors exposed wrong tools: %v", names)
				}
				want := 2
				if disableSearch {
					want = 1
				}
				if len(names) != want {
					return fmt.Errorf("unexpected immediate tools: %v", names)
				}
				return nil
			})
			root := agentrecipe.AgentConfigUpdate{Tools: new([]string{"search_tools", "load_tools"}), Compaction: agentrecipe.CompactionOverrides{Enabled: new(false)}}
			if disableSearch {
				root.Capabilities.Tools = map[string]bool{"search_tools": false}
			}
			setup, err := code.BindSession(t.Context(), code.Config{Root: root}, code.Bindings{Model: m, WorkingDir: t.TempDir(), MCP: mcpCatalog{}})
			if err != nil {
				t.Fatal(err)
			}
			session, err := sdk.NewSession(t.Context(), setup.Root, setup.Config)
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
