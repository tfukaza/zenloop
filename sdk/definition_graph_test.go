package sdk

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/internal/tooltest"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/tool"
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
	frozen := session.preparedDefinition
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
	capabilities, _, err := shared.metaPrompt(tool.DescriptionContext{Context: t.Context()})
	if err != nil {
		t.Fatal(err)
	}
	if len(definitions) != 2 || definitions[0].Name != "original" || definitions[0].Parameters["type"] != "object" || definitions[1].Name != "load_skill" || shared.skills[0].Description != "Original skill" || strings.Contains(capabilities, "Original skill") {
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
	loaded, err := loader.Execute(tool.Context{Context: t.Context(), Files: session.session.files}, json.RawMessage(`{"name":"example"}`))
	if err != nil || !strings.Contains(string(loaded.Data), "ORIGINAL SKILL FILE") {
		t.Fatalf("source skill selection leaked: %v, %v", loaded, err)
	}
}
