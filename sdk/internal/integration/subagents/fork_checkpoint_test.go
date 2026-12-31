package subagents_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/internal/integration/testkit"
)

func TestForkCheckpointCarriesDefinitionOrigin(t *testing.T) {
	agent := &sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.NewScriptedModel(t, "lead")},
		Subagents: []*sdk.Agent{testkit.ChildDefinition("worker")},
	}
	var state sdk.RestoreState
	root := testkit.OpenSession(t, agent, sdk.SessionConfig{Checkpoint: func(c sdk.Checkpoint) error {
		if c.Agent != nil {
			state.Agents = append(state.Agents, *c.Agent)
		}
		state.Agents = append(state.Agents, c.CreatedAgents...)
		return nil
	}})
	children, err := root.PrepareChildren(sdk.SpawnRequest{Name: "worker"})
	if err != nil {
		t.Fatal(err)
	}
	fork := func(source *sdk.Session) *sdk.Session {
		t.Helper()
		child, err := source.Fork()
		if err != nil {
			t.Fatal(err)
		}
		return child
	}
	rootFork := fork(root)
	childFork := fork(children[0])
	rootForkAgain := fork(rootFork)
	childForkAgain := fork(childFork)
	want := map[string]sdk.ForkKind{
		root.ID():           sdk.ForkNone,
		children[0].ID():    sdk.ForkNone,
		rootFork.ID():       sdk.ForkFromRootDefinition,
		rootForkAgain.ID():  sdk.ForkFromRootDefinition,
		childFork.ID():      sdk.ForkFromChildDefinition,
		childForkAgain.ID(): sdk.ForkFromChildDefinition,
	}
	for _, checkpoint := range state.Agents {
		if kind := want[checkpoint.ID]; checkpoint.ForkKind != kind {
			t.Fatalf("agent %s fork kind = %q, want %q", checkpoint.ID, checkpoint.ForkKind, kind)
		}
	}

	raw, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"forked":`) || strings.Contains(string(raw), `"fork_root_binding":`) {
		t.Fatalf("checkpoint retained old fork keys: %s", raw)
	}
	var decoded sdk.RestoreState
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if err := root.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	restored, err := sdk.RestoreSession(t.Context(), agent, sdk.SessionConfig{}, decoded)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = restored.Close(context.Background()) })
	for _, checkpoint := range decoded.Agents {
		member, ok := restored.Agent(checkpoint.ID)
		if !ok || member.Parameters().Model.ModelID() != checkpoint.Model {
			t.Fatalf("agent %s restored from the wrong definition", checkpoint.ID)
		}
	}
	for _, invalid := range []struct {
		index int
		kind  sdk.ForkKind
	}{{0, sdk.ForkFromRootDefinition}, {1, ""}, {1, "other"}} {
		saved := append([]sdk.AgentCheckpoint(nil), decoded.Agents...)
		saved[invalid.index].ForkKind = invalid.kind
		if s, err := sdk.RestoreSession(t.Context(), agent, sdk.SessionConfig{}, sdk.RestoreState{Agents: saved}); err == nil {
			_ = s.Close(context.Background())
			t.Fatalf("restored agent with invalid fork kind %q", invalid.kind)
		}
	}
}
