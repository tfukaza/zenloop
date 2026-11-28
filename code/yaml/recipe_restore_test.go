package yaml_test

import (
	"context"
	agentrecipe "github.com/tfukaza/zenloop/sdk/recipe"
	"os"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/code"
	codeyaml "github.com/tfukaza/zenloop/code/yaml"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/model"
)

func TestSavedChildReloadUsesNamedDefinition(t *testing.T) {
	dir := t.TempDir()
	writeHarnessFile(t, dir, ".zenloop/config.yaml", "model: {id: child-model}\noutput_schema: {type: object, properties: {ok: {type: boolean}}}\nsubagents: [reviewer]\n")
	writeHarnessFile(t, dir, ".zenloop/agents/reviewer.yaml", "version: 1\nkind: Agent\nname: reviewer\nsystem_prompt: Original review\n")
	cfg := codeyaml.SessionConfig{
		WorkingDir: dir, ResolveModel: func(_ context.Context, definition code.ModelDefinition) (model.Model, error) {
			return recipeTestModel(definition.ID), nil
		},
		RootOverrides: agentrecipe.AgentConfigUpdate{Model: agentrecipe.ModelOverrides{ID: new("root-model")}},
	}
	setup, _, _, err := codeyaml.OpenSession(t.Context(), cfg, codeyaml.OpenOptions{Persist: true})
	if err != nil {
		t.Fatal(err)
	}
	child := setup.Root.Subagents[0]
	if setup.Root.OutputSchema == nil || child.OutputSchema != nil {
		t.Fatal("fixture must give the root a schema and the child no schema")
	}
	writeHarnessFile(t, dir, ".zenloop/agents/reviewer.yaml", "version: 1\nkind: Agent\nname: reviewer\nsystem_prompt: Updated review\n")
	patch, err := child.Callbacks.ReloadConfig(t.Context(), child)
	if err != nil {
		t.Fatal(err)
	}
	if patch.OutputSchema == nil || *patch.OutputSchema != nil || *patch.Parameters.SystemPrompt != "Updated review" || (*patch.Parameters.Model).ModelID() != "child-model" {
		t.Fatalf("child reload did not preserve its own binding: %+v", patch)
	}
	bound, _, _, err := codeyaml.OpenSession(t.Context(), cfg, codeyaml.OpenOptions{Recipe: patch.CheckpointBinding})
	if err != nil {
		t.Fatal(err)
	}
	rebound, err := bound.Config.RestoreAgent(t.Context(), sdk.AgentCheckpoint{Name: child.Name, Binding: patch.CheckpointBinding})
	if err != nil || rebound.OutputSchema != nil || rebound.Parameters.SystemPrompt != "Updated review" || rebound.Parameters.Model.ModelID() != "child-model" {
		t.Fatalf("rebound child: %+v, %v", rebound, err)
	}
}

func TestSavedSkillResolvesFromSessionDirectory(t *testing.T) {
	dir := t.TempDir()
	writeHarnessFile(t, dir, ".zenloop/config.yaml", "model: {id: test}\nskills: [project-only]\n")
	path := writeHarnessFile(t, dir, ".agents/skills/project-only/SKILL.md", "---\nname: project-only\ndescription: Project fixture\n---\nReview changes.")
	writeHarnessFile(t, dir, ".agents/skills/unassigned/SKILL.md", "---\nname: unassigned\ndescription: Unassigned fixture\n---\nPrivate instructions")
	model := harnessModel(func(context.Context, model.Request) (model.Response, error) {
		t.Error("binding ran inference")
		return model.Response{}, nil
	})
	cfg := codeyaml.SessionConfig{WorkingDir: dir, Model: model}
	_, recipe, _, err := codeyaml.OpenSession(t.Context(), cfg, codeyaml.OpenOptions{Persist: true})
	if err != nil {
		t.Fatal(err)
	}
	writeHarnessFile(t, dir, ".zenloop/config.yaml", "invalid: [")
	setup, _, _, err := codeyaml.OpenSession(t.Context(), cfg, codeyaml.OpenOptions{Recipe: recipe})
	if err != nil {
		t.Fatal(err)
	}
	session, err := sdk.NewSession(t.Context(), setup.Root, setup.Config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close(context.Background()) })
	if skills := session.EffectiveDefinition().Skills; len(skills) != 1 || skills[0].Name != "project-only" {
		t.Fatalf("saved recipe enabled the wrong skills: %+v", skills)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := codeyaml.OpenSession(t.Context(), cfg, codeyaml.OpenOptions{Recipe: recipe}); err == nil || !strings.Contains(err.Error(), "saved skill") {
		t.Fatalf("missing saved skill: %v", err)
	}
}

type recipeTestModel string

func (m recipeTestModel) ModelID() string { return string(m) }
func (m recipeTestModel) Generate(context.Context, model.Request) (model.Response, error) {
	panic("binding must not run inference")
}
