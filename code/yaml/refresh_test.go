package yaml_test

import (
	"context"
	"testing"

	"github.com/tfukaza/zenloop/code"
	codeyaml "github.com/tfukaza/zenloop/code/yaml"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/model"
)

func TestReloadTargetsInvokingFileAgentAndPreservesExistingSiblings(t *testing.T) {
	dir := t.TempDir()
	writeHarnessFile(t, dir, ".zenloop/config.yaml", "model: {id: test}\ncompaction: {enabled: false}\nsystem_prompt: ROOT OLD\ntools: []\nsubagents: [child]\n")
	childFile := ".zenloop/agents/child.md"
	writeChild := func(prompt string) {
		writeHarnessFile(t, dir, childFile, "---\nname: child\ndescription: Child\ntools: []\nsubagents: []\n---\n"+prompt)
	}
	writeChild("CHILD OLD")
	m := harnessModel(func(context.Context, model.Request) (model.Response, error) {
		return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"}), StopReason: model.Complete}, nil
	})
	root, err := codeyaml.NewSession(t.Context(), codeyaml.SessionConfig{WorkingDir: dir, Model: m, ResolveModel: func(context.Context, code.ModelDefinition) (model.Model, error) { return m, nil }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close(context.Background()) })
	children, err := root.Spawn(sdk.SpawnRequest{Name: "child", Instruction: "task"}, sdk.SpawnRequest{Name: "child", Instruction: "task"})
	if err != nil {
		t.Fatal(err)
	}
	child, sibling := children[0], children[1]
	writeChild("CHILD NEW")
	if _, err := reloadForTest(t.Context(), child); err != nil {
		t.Fatal(err)
	}
	if err := root.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	if child.Parameters().SystemPrompt != "CHILD NEW" || sibling.Parameters().SystemPrompt != "CHILD OLD" || root.Parameters().SystemPrompt != "ROOT OLD" {
		t.Fatalf("reload escaped invoking agent: root=%q child=%q sibling=%q", root.Parameters().SystemPrompt, child.Parameters().SystemPrompt, sibling.Parameters().SystemPrompt)
	}
	writeHarnessFile(t, dir, childFile, "broken frontmatter")
	if _, err := reloadForTest(t.Context(), child); err == nil {
		t.Fatal("malformed source reload succeeded")
	}
	if child.Parameters().SystemPrompt != "CHILD NEW" {
		t.Fatal("failed reload changed child configuration")
	}
}
