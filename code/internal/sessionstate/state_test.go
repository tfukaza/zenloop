package sessionstate_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/code/internal/sessionstate"
	codeyaml "github.com/tfukaza/zenloop/code/yaml"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/model"
)

type fixtureModel string

func (m fixtureModel) ModelID() string { return string(m) }
func (m fixtureModel) Generate(_ context.Context, _ model.Request) (model.Response, error) {
	return model.Response{
		Message:    model.NewMessage(model.MessageInput{Role: model.Assistant, Text: string(m) + " answer"}),
		StopReason: model.Complete,
	}, nil
}

func TestRestoreRetainsChildConversationAndOutcome(t *testing.T) {
	t.Setenv("ZENLOOP_STATE_DIR", t.TempDir())
	project := t.TempDir()
	configDir := filepath.Join(project, ".zenloop")
	if err := os.MkdirAll(filepath.Join(configDir, "agents"), 0700); err != nil {
		t.Fatal(err)
	}
	write := func(file, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(configDir, file), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("config.yaml", "root:\n  model: {id: leader}\n  compaction: {enabled: false}\n  system_prompt_sections: [identity]\n  tools: []\n  subagents: [reviewer]\ndefaults:\n  compaction: {enabled: false}\n")
	write("agents/review.yaml", "version: 1\nkind: Agent\nname: reviewer\nmodel: {id: reviewer}\ntools: []\n")
	cfg := codeyaml.SessionConfig{WorkingDir: project, ResolveModel: func(_ context.Context, def code.ModelDefinition) (model.Model, error) {
		return fixtureModel(def.ID), nil
	}}
	store, err := sessionstate.Open(project)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ctx := t.Context()
	setup, recipe, _, err := codeyaml.OpenSession(ctx, cfg, codeyaml.OpenOptions{Persist: true})
	if err != nil {
		t.Fatal(err)
	}
	root, err := store.Create(ctx, recipe, setup)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close(context.Background()) })
	children, err := root.Spawn(sdk.SpawnRequest{Name: "reviewer", Instruction: "Review"})
	if err != nil {
		t.Fatal(err)
	}
	if err := root.Start("Lead"); err != nil {
		t.Fatal(err)
	}
	if err := root.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	child := children[0]
	childTasks := child.Tasks()
	if len(childTasks) != 1 {
		t.Fatalf("unexpected child tasks: %v", childTasks)
	}
	childTask := childTasks[0].ID()
	if err := root.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(configDir, "agents/review.yaml")); err != nil {
		t.Fatal(err)
	}
	saved, err := store.Get(root.ID())
	if err != nil {
		t.Fatal(err)
	}
	var identityRevision uint64
	for _, agent := range saved.State.Agents {
		if agent.ID != root.ID() {
			continue
		}
		if !agent.RuntimeSeeded || agent.RuntimeRevision == 0 {
			t.Fatalf("catalog metadata lost after later checkpoints: %+v", agent)
		}
		for _, entry := range agent.Messages {
			if entry.Runtime.Key == "identity/self" {
				identityRevision = entry.Runtime.Revision
			}
		}
	}
	if identityRevision == 0 {
		t.Fatal("typed identity was lost during journal replay")
	}
	setup, _, _, err = codeyaml.OpenSession(ctx, cfg, codeyaml.OpenOptions{Recipe: saved.Recipe})
	if err != nil {
		t.Fatal(err)
	}
	restored, err := store.Restore(ctx, &saved, setup)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close(context.Background())
	restoredChild, ok := restored.Agent(child.ID())
	if !ok || restoredChild.Snapshot().ParentID != restored.ID() {
		t.Fatalf("child relationship was lost: %v", restored.Agents())
	}
	if !restoredChild.ContextWindow().Equal(child.ContextWindow()) {
		t.Fatal("child history changed")
	}
	if err := restored.Start("Follow up"); err != nil {
		t.Fatal(err)
	}
	if err := restored.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	identities := 0
	for _, entry := range restored.ContextWindow().All() {
		if entry.Runtime.Key == "identity/self" {
			identities++
			if entry.Runtime.Revision != identityRevision {
				t.Fatalf("identity revision changed after restore: %v", entry.Runtime)
			}
		}
	}
	if identities != 1 {
		t.Fatalf("restored history has %d identity entries, want one", identities)
	}
	tasks := restoredChild.Tasks()
	if len(tasks) != 1 || tasks[0].ID() != childTask {
		t.Fatalf("child task identity changed: %v", tasks)
	}
	result, err := tasks[0].Wait(ctx)
	if err != nil || result.Text != "reviewer answer" {
		t.Fatalf("child outcome: %+v, %v", result, err)
	}
}
