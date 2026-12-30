package code

import (
	"testing"

	agentrecipe "github.com/tfukaza/zenloop/code/recipe"
)

func TestModelOptionsSnapshotOwnership(t *testing.T) {
	type options struct {
		Enabled *bool
		Schema  map[string]any
		Data    []byte
	}
	enabled := true
	original := &options{Enabled: &enabled, Schema: map[string]any{"fields": []string{"first"}}, Data: []byte("old")}
	value, err := snapshotModelOptions(original)
	if err != nil {
		t.Fatal(err)
	}
	clone := value.(*options)
	enabled = false
	original.Schema["fields"].([]string)[0] = "changed"
	original.Data[0] = 'x'
	if !*clone.Enabled || clone.Schema["fields"].([]string)[0] != "first" || string(clone.Data) != "old" {
		t.Fatal("snapshot aliases caller")
	}
	cyclic := map[string]any{}
	cyclic["self"] = cyclic
	if _, err := snapshotModelOptions(cyclic); err == nil {
		t.Fatal("cyclic options accepted")
	}
	if _, err := snapshotModelOptions(func() {}); err == nil {
		t.Fatal("executable options accepted")
	}
}

func TestReasoningFieldsMergeAndClear(t *testing.T) {
	base := DefaultAgentConfig()
	base.Model = ModelDefinition{Client: "openai", ID: "test", MaxOutputTokens: 4096, InputContextWindowTokens: 10000, ReasoningEffort: "high"}
	inherited, err := ResolveAgentConfig(base, agentrecipe.AgentConfigUpdate{Model: agentrecipe.ModelOverrides{ID: new("next")}})
	if err != nil || inherited.Model.ReasoningEffort != "high" {
		t.Fatalf("inherit: %+v %v", inherited.Model, err)
	}
	cleared, err := ResolveAgentConfig(base, agentrecipe.AgentConfigUpdate{Model: agentrecipe.ModelOverrides{ReasoningEffort: new("")}})
	if err != nil || cleared.Model.ReasoningEffort != "" {
		t.Fatalf("clear: %+v %v", cleared.Model, err)
	}
	switched, err := ResolveAgentConfig(base, agentrecipe.AgentConfigUpdate{Model: agentrecipe.ModelOverrides{Client: new("google"), ThinkingLevel: new("low")}})
	if err != nil || switched.Model.ReasoningEffort != "" || switched.Model.ThinkingLevel != "low" || switched.Model.MaxOutputTokens != 4096 || switched.Model.InputContextWindowTokens != 10000 {
		t.Fatalf("switch: %+v %v", switched.Model, err)
	}
	for _, m := range []ModelDefinition{{Client: "openai", ThinkingLevel: "high"}, {Client: "google", ReasoningEffort: "high"}, {Client: "anthropic", ReasoningEffort: "high"}, {Client: "inception", Effort: "high"}, {Client: "openrouter", ThinkingLevel: "high"}} {
		m.ID = "test"
		m.MaxOutputTokens = 4096
		base.Model = m
		bindings, err := ConfigureClients(Bindings{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := SelectModel(t.Context(), base.Model, bindings.Clients); err == nil {
			t.Fatalf("wrong-provider settings accepted: %+v", m)
		}
	}
}

func TestNativeReasoningFieldsInheritAndClear(t *testing.T) {
	cases := []struct {
		provider string
		set      func(*ModelDefinition)
		patch    agentrecipe.ModelOverrides
		read     func(ModelDefinition) string
	}{
		{"openai", func(m *ModelDefinition) { m.ReasoningEffort = "high" }, agentrecipe.ModelOverrides{ReasoningEffort: new("")}, func(m ModelDefinition) string { return m.ReasoningEffort }},
		{"openrouter", func(m *ModelDefinition) { m.ReasoningEffort = "high" }, agentrecipe.ModelOverrides{ReasoningEffort: new("")}, func(m ModelDefinition) string { return m.ReasoningEffort }},
		{"inception", func(m *ModelDefinition) { m.ReasoningEffort = "high" }, agentrecipe.ModelOverrides{ReasoningEffort: new("")}, func(m ModelDefinition) string { return m.ReasoningEffort }},
		{"anthropic", func(m *ModelDefinition) { m.Effort = "high" }, agentrecipe.ModelOverrides{Effort: new("")}, func(m ModelDefinition) string { return m.Effort }},
		{"google", func(m *ModelDefinition) { m.ThinkingLevel = "high" }, agentrecipe.ModelOverrides{ThinkingLevel: new("")}, func(m ModelDefinition) string { return m.ThinkingLevel }},
	}
	for _, tc := range cases {
		t.Run(tc.provider, func(t *testing.T) {
			base := DefaultAgentConfig()
			base.Model.Client = tc.provider
			base.Model.ID = "test"
			tc.set(&base.Model)
			inherited, err := ResolveAgentConfig(base, agentrecipe.AgentConfigUpdate{Model: agentrecipe.ModelOverrides{ID: new("next")}})
			if err != nil || tc.read(inherited.Model) != "high" {
				t.Fatalf("inherit: %+v %v", inherited.Model, err)
			}
			cleared, err := ResolveAgentConfig(base, agentrecipe.AgentConfigUpdate{Model: tc.patch})
			if err != nil || tc.read(cleared.Model) != "" {
				t.Fatalf("clear: %+v %v", cleared.Model, err)
			}
		})
	}
}

func TestNativeReasoningInfersSingleCompiledProvider(t *testing.T) {
	names := Providers()
	if len(names) != 1 {
		t.Skip("requires a single-provider build")
	}
	base := DefaultAgentConfig()
	base.Model.ID = "test"
	switch names[0] {
	case "openai", "inception", "openrouter":
		base.Model.ReasoningEffort = "high"
	case "anthropic":
		base.Model.Effort = "high"
	case "google":
		base.Model.ThinkingLevel = "high"
	}
	if _, err := ResolveAgentConfig(base); err != nil {
		t.Fatal(err)
	}
	bindings, err := ConfigureClients(Bindings{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := SelectModel(t.Context(), base.Model, bindings.Clients); err != nil {
		t.Fatal(err)
	}
}
