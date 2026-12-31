package sessionstate_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/code/internal/sessionstate"
	codeyaml "github.com/tfukaza/zenloop/code/yaml"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
)

func TestRestoreOmitsDeletedSubtreeAndKeepsParentReport(t *testing.T) {
	t.Setenv("ZENLOOP_STATE_DIR", t.TempDir())
	project := t.TempDir()
	store, err := sessionstate.Open(project)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	leaf := &sdk.Agent{Name: "leaf", Description: "leaf", Parameters: agentctx.AgentParameters{Model: fixtureModel("leaf")}}
	branch := &sdk.Agent{Name: "branch", Description: "branch", Parameters: agentctx.AgentParameters{Model: fixtureModel("branch")}, Subagents: []*sdk.Agent{leaf}}
	setup := code.SessionSetup{
		Root:   &sdk.Agent{Parameters: agentctx.AgentParameters{Model: fixtureModel("root")}, Subagents: []*sdk.Agent{branch}},
		Config: sdk.SessionConfig{WorkingDir: project},
	}
	ctx := t.Context()
	root, err := store.Create(ctx, json.RawMessage(`{}`), setup)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close(context.Background()) })
	children, err := root.PrepareChildren(sdk.SpawnRequest{Name: "branch", Instruction: "branch work"})
	if err != nil {
		t.Fatal(err)
	}
	child := children[0]
	_, err = child.PrepareChildren(sdk.SpawnRequest{Name: "leaf", Instruction: "leaf work"})
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start("begin"); err != nil {
		t.Fatal(err)
	} else if _, err := child.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if err := root.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if err := child.Delete(ctx); err != nil {
		t.Fatal(err)
	}
	if err := root.Close(ctx); err != nil {
		t.Fatal(err)
	}
	saved, err := store.Get(root.ID())
	if err != nil {
		t.Fatal(err)
	}
	if len(saved.State.Agents) != 3 {
		t.Fatalf("saved tree: %+v", saved.State.Agents)
	}
	for _, agent := range saved.State.Agents[1:] {
		if agent.Status != sdk.AgentDeleted || agent.RunStatus != "" || len(agent.Messages) != 0 {
			t.Fatalf("removed agent in the journal projection: %+v", agent)
		}
	}
	restored, err := store.Restore(ctx, &saved, setup)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = restored.Close(context.Background()) })
	if len(restored.Agents()) != 1 || restored.Snapshot().Status != sdk.AgentUnassigned {
		t.Fatalf("restore changed the surviving root: %+v", restored.Agents())
	}
	for _, message := range restored.History().All() {
		if strings.Contains(message.Text(), "branch answer") {
			return
		}
	}
	t.Fatal("parent conversation lost the child report")
}

type fixtureModel string

func (m fixtureModel) ModelID() string { return string(m) }
func (m fixtureModel) Generate(_ context.Context, _ model.Request) (model.Response, error) {
	return model.Response{
		Message:    model.NewMessage(model.MessageInput{Role: model.Assistant, Text: string(m) + " answer"}),
		StopReason: model.Complete,
	}, nil
}

func TestRestoreRetainsChildConversation(t *testing.T) {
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
	children, err := root.PrepareChildren(sdk.SpawnRequest{Name: "reviewer", Instruction: "Review"})
	if err != nil {
		t.Fatal(err)
	}
	if err := children[0].Start(""); err != nil {
		t.Fatal(err)
	}
	if err := root.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if err := root.Start("Lead"); err != nil {
		t.Fatal(err)
	}
	if err := root.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	child := children[0]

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
	if _, err := restoredChild.Wait(ctx); !errors.Is(err, sdk.ErrResultUnavailable) {
		t.Fatalf("restored child result: %v", err)
	}
}
