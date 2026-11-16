package yaml_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	codeyaml "github.com/tfukaza/zenloop/code/yaml"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/work"
)

func TestHarnessExecutionBinding(t *testing.T) {
	dir := t.TempDir()
	writeHarnessFile(t, dir, ".agent/config.yaml", `model: {id: example}
tools: [bash, wait_tool, wait_agent, list_background, cancel_background]
execution:
  bash: {mode: model-choice, lifetime: task, timeout: 15m}
subagents: [reviewer]
`)
	writeHarnessFile(t, dir, ".agent/subagent/reviewer.md", `---
name: reviewer
description: Review code
tools: [bash]
execution:
  bash: {mode: background-only}
subagents: []
---
`)
	recorder := &modelRecorder{}
	cfg, err := loadEffectiveSession(t, t.Context(), codeyaml.SessionConfig{WorkingDir: dir, ResolveModel: recorder.factory})
	if err != nil {
		t.Fatal(err)
	}
	rootPolicy := tool.Execution(cfg.Root.Tools[0])
	childPolicy := tool.Execution(cfg.Root.Subagents[0].Tools[0])
	if rootPolicy.Mode != tool.ModelChoice || childPolicy.Mode != tool.BackgroundOnly || rootPolicy.Lifetime != work.TaskLifetime || childPolicy.Lifetime != work.TaskLifetime || rootPolicy.Timeout != 15*time.Minute || childPolicy.Timeout != 15*time.Minute {
		t.Fatalf("root=%+v child=%+v", rootPolicy, childPolicy)
	}
	if len(cfg.Root.Tools) != 5 {
		t.Fatalf("control selection: %d", len(cfg.Root.Tools))
	}
}

func TestHarnessDefaultShellCanChooseBackground(t *testing.T) {
	dir := t.TempDir()
	recorder := &modelRecorder{}
	cfg, err := loadEffectiveSession(t, t.Context(), codeyaml.SessionConfig{WorkingDir: dir, ResolveModel: recorder.factory, RootOverrides: rootModelOverride("example")})
	if err != nil {
		t.Fatal(err)
	}
	for _, selected := range cfg.Root.Tools {
		policy := tool.Execution(selected)
		want := tool.ForegroundOnly
		if selected.Definition().Name == "bash" {
			want = tool.ModelChoice
		}
		if policy.Mode != want {
			t.Fatalf("%s execution=%v want=%v", selected.Definition().Name, policy.Mode, want)
		}
	}
}

func TestHarnessReloadPreservesAdmittedExecution(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	dir := t.TempDir()
	writeHarnessFile(t, dir, ".agent/config.yaml", "tools: [bash]\nexecution: {bash: {mode: model-choice, timeout: 4s}}\n")
	config := codeyaml.SessionConfig{WorkingDir: dir, Model: harnessModel(func(context.Context, model.Request) (model.Response, error) {
		return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"}), StopReason: model.Complete}, nil
	})}
	session, err := codeyaml.NewSession(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close(context.Background())
	job, err := session.StartTool("bash", json.RawMessage(`{"command":"while ! test -f release; do sleep 0.01; done; printf 'old result'"}`))
	if err != nil {
		t.Fatal(err)
	}
	writeHarnessFile(t, dir, ".agent/config.yaml", "tools: [bash]\nexecution: {bash: {mode: background-only, timeout: 1ns}}\n")
	op, err := codeyaml.ReloadSession(ctx, session, config)
	if err != nil {
		t.Fatal(err)
	}
	task, err := op.Wait(ctx)
	if err == nil && task == nil {
		err = session.Start("Continue with the updated configuration.")
		if err == nil {
			tasks := session.Tasks()
			task = tasks[len(tasks)-1]
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	// Wait only for the update task: the admitted background job is released below.
	if _, err := task.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	policy := tool.Execution(session.Definition().Tools[0])
	if policy.Mode != tool.BackgroundOnly || policy.Timeout != time.Nanosecond {
		t.Fatalf("new policy=%+v", policy)
	}
	if err := os.WriteFile(filepath.Join(dir, "release"), []byte("go"), 0600); err != nil {
		t.Fatal(err)
	}
	text, err := job.Wait(ctx)
	if err != nil || !strings.Contains(string(text), "old result") {
		t.Fatalf("admitted execution changed: %q %v", text, err)
	}
	if err := session.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
}
