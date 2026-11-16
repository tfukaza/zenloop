package yaml_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	codeyaml "github.com/tfukaza/zenloop/code/yaml"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/model"
)

func TestLoadDeletionPolicy(t *testing.T) {
	for _, root := range []bool{false, true} {
		t.Run(fmt.Sprint(root), func(t *testing.T) {
			dir := t.TempDir()
			writeHarnessFile(t, dir, ".agent/config.yaml", fmt.Sprintf("model: {id: test}\ndelete_on_task_end: %t\nsubagents: [inherited, retained]\n", root))
			writeHarnessFile(t, dir, ".agent/subagent/inherited.md", "---\nname: inherited\ndescription: Inherits policy\nsubagents: []\n---\n")
			writeHarnessFile(t, dir, ".agent/subagent/retained.md", "---\nname: retained\ndescription: Keeps its history\ndelete_on_task_end: false\nsubagents: []\n---\n")
			recorder := &modelRecorder{}
			cfg, err := loadEffectiveSession(t, t.Context(), codeyaml.SessionConfig{WorkingDir: dir, ResolveModel: recorder.factory})
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Root.Parameters.DeleteOnTaskEnd != root || cfg.Root.Subagents[0].Parameters.DeleteOnTaskEnd != root || cfg.Root.Subagents[1].Parameters.DeleteOnTaskEnd {
				t.Fatalf("incorrect inherited policy: %+v", cfg.Root)
			}
		})
	}
	for _, value := range []string{"null", "[true]", "maybe"} {
		t.Run(value, func(t *testing.T) {
			dir := t.TempDir()
			writeHarnessFile(t, dir, ".agent/config.yaml", "model: {id: test}\ndelete_on_task_end: "+value+"\n")
			if _, err := loadEffectiveSession(t, t.Context(), codeyaml.SessionConfig{WorkingDir: dir, Model: harnessModel(func(context.Context, model.Request) (model.Response, error) {
				t.Error("invalid policy invoked model")
				return model.Response{}, nil
			})}); err == nil {
				t.Fatal("invalid policy accepted")
			}
		})
	}
}

func TestReloadCanDisableTaskEndDeletion(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	dir := t.TempDir()
	writeHarnessFile(t, dir, ".agent/config.yaml", "delete_on_task_end: true\ntools: []\n")
	cfg := codeyaml.SessionConfig{WorkingDir: dir, Model: harnessModel(func(context.Context, model.Request) (model.Response, error) {
		return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"}), StopReason: model.Complete}, nil
	})}
	s, err := codeyaml.NewSession(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(context.Background())
	writeHarnessFile(t, dir, ".agent/config.yaml", "delete_on_task_end: false\ntools: []\n")
	op, err := codeyaml.ReloadSession(ctx, s, cfg)
	if err != nil {
		t.Fatal(err)
	}
	task, err := op.Wait(ctx)
	if err == nil && task == nil {
		err = s.Start("Continue with the updated configuration.")
	}
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if err = s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if s.Parameters().DeleteOnTaskEnd || s.Snapshot().Status != sdk.AgentIdle {
		t.Fatal("reload did not retain root")
	}
}
