package code_test

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/code"
	agentrecipe "github.com/tfukaza/zenloop/code/recipe"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/credential"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
)

func TestInvalidEffectiveSettings(t *testing.T) {
	for name, override := range map[string]agentrecipe.AgentConfigUpdate{
		"zero calls":            {Limits: agentrecipe.LimitsOverrides{MaxModelCalls: new(0)}},
		"negative calls":        {Limits: agentrecipe.LimitsOverrides{MaxModelCalls: new(-1)}},
		"negative concurrency":  {Limits: agentrecipe.LimitsOverrides{MaxConcurrentTools: new(-1)}},
		"zero model timeout":    {Limits: agentrecipe.LimitsOverrides{ModelTimeout: new(time.Duration(0))}},
		"negative tool timeout": {Limits: agentrecipe.LimitsOverrides{ToolTimeout: new(-time.Second)}},
		"zero output":           {Model: agentrecipe.ModelOverrides{MaxOutputTokens: new(0)}},
		"unknown tool":          {Tools: new([]string{"load_skill"})},
		"duplicate tool":        {Tools: new([]string{"bash", "bash"})},
		"blank skill":           {Skills: new([]string{" "})},
		"duplicate skill":       {Skills: new([]string{"review", "review"})},
		"blank subagent":        {Subagents: new([]string{""})},
		"duplicate subagent":    {Subagents: new([]string{"reviewer", "reviewer"})},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := code.BindSession(t.Context(), code.Config{Root: override}, code.Bindings{Model: &apiModel{}}); err == nil {
				t.Fatal("invalid effective configuration accepted")
			}
		})
	}
}

func TestHarnessSettingsDefaults(t *testing.T) {
	defaults := code.DefaultAgentConfig()
	if !reflect.DeepEqual(defaults.Tools, []string{"read", "write", "edit", "bash", "search", "glob"}) || len(defaults.Skills) != 0 || len(defaults.Subagents) != 0 {
		t.Fatalf("unexpected default selections: %+v", defaults)
	}
	if defaults.Model.Client != "" || defaults.Model.ID != "" || defaults.Model.MaxOutputTokens != 4096 {
		t.Fatalf("model defaults: %+v", defaults.Model)
	}
	if defaults.Limits.MaxModelCalls != 32 || defaults.Limits.MaxConcurrentTools != 4 || defaults.Limits.ModelTimeout != 120*time.Second || defaults.Limits.ToolTimeout != 60*time.Second {
		t.Fatalf("execution defaults: %+v", defaults.Limits)
	}
	defaults.Tools[0] = "changed"
	if code.DefaultAgentConfig().Tools[0] != "read" {
		t.Fatal("default selection slices shared across sessions")
	}
}

func TestClientDefaultsAndExplicitEmpty(t *testing.T) {
	for _, tc := range []struct {
		clients  map[string]code.ClientDefinition
		selected string
		valid    bool
	}{
		{nil, "openai", true},
		{map[string]code.ClientDefinition{}, "openai", false},
		{map[string]code.ClientDefinition{"company": {Provider: "openai"}}, "", true},
		{map[string]code.ClientDefinition{"one": {Provider: "openai"}, "two": {Provider: "openai"}}, "", false},
	} {
		if !slices.Contains(code.Providers(), "openai") {
			t.Skip("OpenAI not compiled")
		}
		_, err := code.BindSession(t.Context(), code.Config{Clients: tc.clients, Root: agentrecipe.AgentConfigUpdate{Model: agentrecipe.ModelOverrides{Client: &tc.selected, ID: new("test")}, Compaction: agentrecipe.CompactionOverrides{Enabled: new(false)}}}, code.Bindings{WorkingDir: t.TempDir()})
		if (err == nil) != tc.valid {
			t.Fatalf("clients=%v selected=%q error=%v", tc.clients, tc.selected, err)
		}
	}
}
func TestGatewayCompiledHelperUsesSelectedRegistry(t *testing.T) {
	if !slices.Contains(code.Providers(), "openai") {
		t.Skip("OpenAI not compiled")
	}
	client, err := openai.NewClient(openai.ClientConfig{Connection: provider.ConnectionConfig{Gateway: &provider.GatewayConfig{URL: "http://127.0.0.1:4000/v1", Credential: credential.Config{Source: credential.None}}}})
	if err != nil {
		t.Fatal(err)
	}
	clients, _ := model.NewClientSet(map[string]model.Client{"company": client})
	helper, err := clients.SelectModel("company", openai.ModelConfig{Model: "helper", InputContextWindowTokens: 10000})
	if err != nil {
		t.Fatal(err)
	}
	_, err = code.BindSession(t.Context(), code.Config{Root: agentrecipe.AgentConfigUpdate{Model: agentrecipe.ModelOverrides{Client: new("company"), ID: new("root")}, Compaction: agentrecipe.CompactionOverrides{Enabled: new(false)}}}, code.Bindings{WorkingDir: t.TempDir(), Clients: clients, Subagents: []*sdk.Agent{{Name: "helper", Description: "compiled helper", Parameters: agentctx.AgentParameters{Model: helper}}}})
	if err != nil {
		t.Fatal(err)
	}
}
