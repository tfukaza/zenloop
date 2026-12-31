package subagents_test

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/internal/integration/testkit"
)

func TestForkCheckpointRetainsSourceDefinition(t *testing.T) {
	worker := testkit.ChildDefinition("worker")
	worker.Parameters.MaxModelCalls = 7
	worker.Subagents = []*sdk.Agent{testkit.ChildDefinition("leaf")}
	agent := &sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.NewScriptedModel(t, "lead")},
		Subagents: []*sdk.Agent{worker},
	}
	var state sdk.RestoreState
	root := testkit.OpenSession(t, agent, sdk.SessionConfig{Checkpoint: func(c sdk.Checkpoint) error {
		if c.Agent != nil {
			index := slices.IndexFunc(state.Agents, func(agent sdk.AgentCheckpoint) bool { return agent.ID == c.Agent.ID })
			if index < 0 {
				state.Agents = append(state.Agents, *c.Agent)
			} else {
				state.Agents[index] = *c.Agent
			}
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
	leaves, err := childFork.PrepareChildren(sdk.SpawnRequest{Name: "leaf"})
	if err != nil {
		t.Fatal(err)
	}
	leafFork := fork(leaves[0])
	update, err := children[0].Update(t.Context(), sdk.AgentUpdate{Parameters: sdk.AgentParametersUpdate{ResumeOnChildReply: new(false)}})
	if err != nil {
		t.Fatal(err)
	}
	if err := update.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{
		root.ID():           {},
		children[0].ID():    {"worker"},
		rootFork.ID():       {},
		rootForkAgain.ID():  {},
		childFork.ID():      {"worker"},
		childForkAgain.ID(): {"worker"},
		leaves[0].ID():      {"worker", "leaf"},
		leafFork.ID():       {"worker", "leaf"},
	}
	for _, checkpoint := range state.Agents {
		if path, ok := want[checkpoint.ID]; !ok || checkpoint.DefinitionPath == nil || !slices.Equal(checkpoint.DefinitionPath, path) {
			t.Fatalf("agent %s definition path = %q, want %q", checkpoint.ID, checkpoint.DefinitionPath, path)
		}
	}

	raw, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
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
		if parameters := member.Parameters(); *parameters.ResumeOnChildReply != (checkpoint.ID != children[0].ID()) {
			t.Fatalf("agent %s restored with the wrong reply policy", checkpoint.ID)
		}
	}
	for _, invalid := range []struct {
		index int
		path  []string
	}{{0, []string{"worker"}}, {1, nil}, {1, []string{"unknown"}}} {
		saved := append([]sdk.AgentCheckpoint(nil), decoded.Agents...)
		saved[invalid.index].DefinitionPath = invalid.path
		if s, err := sdk.RestoreSession(t.Context(), agent, sdk.SessionConfig{}, sdk.RestoreState{Agents: saved}); err == nil {
			_ = s.Close(context.Background())
			t.Fatalf("restored agent with invalid definition path %q", invalid.path)
		}
	}
}
