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

func TestListDefinitionsResolvesNamedAndFileReferences(t *testing.T) {
	dir := t.TempDir()
	writeHarnessFile(t, dir, ".zenloop/agents/reviewer.md", "---\nname: reviewer\ndescription: Review work\n---\nReview it.")
	writeHarnessFile(t, dir, ".zenloop/team/review.yaml", `
version: 1
kind: Team
name: review
lead: lead
roles:
  - name: lead
    agent: ../agents/reviewer.md
    instruction: Summarize the review
  - name: peer
    agent: agent:reviewer
    instruction: Review the change
`)
	writeHarnessFile(t, dir, ".zenloop/workflows/quality.yaml", `
version: 1
kind: Workflow
name: quality
steps:
  - name: pass
    repeat:
      limit: 3
      until: {value: steps.review.approved, equals: true}
      steps:
        - name: review
          invoke: {definition: "team:review"}
`)
	items, err := codeyaml.ListDefinitions(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 3 || items[0].Kind != "Agent" || items[0].Name != "reviewer" ||
		items[1].Kind != "Team" || items[1].Name != "review" || items[2].Kind != "Workflow" || items[2].Name != "quality" {
		t.Fatalf("unexpected definitions: %+v", items)
	}
}

func TestListDefinitionsRejectsInvalidGraph(t *testing.T) {
	for _, tc := range []struct{ name, steps, want string }{
		{"cycle", "  - name: again\n    invoke: {definition: './flow.yaml'}\n", "definition cycle"},
		{"missing", "  - name: next\n    invoke: {definition: 'agent:missing'}\n", "unknown definition"},
		{"ambiguous", "  - name: both\n    parallel: []\n    sequence: []\n", "exactly one"},
		{"unknown field", "  - name: wrong\n    unknown: true\n", "field unknown"},
		{"unbounded loop", "  - name: forever\n    repeat: {limit: 0}\n", "positive limit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeHarnessFile(t, dir, ".zenloop/workflows/flow.yaml", "version: 1\nkind: Workflow\nname: build\nsteps:\n"+tc.steps)
			_, err := codeyaml.ListDefinitions(t.Context(), dir)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("wanted %q, got %v", tc.want, err)
			}
		})
	}
}

func TestHarnessExecutionBinding(t *testing.T) {
	dir := t.TempDir()
	writeHarnessFile(t, dir, ".zenloop/config.yaml", `model: {id: example}
tools: [bash, wait_tool, wait_agent, list_background, cancel_background]
execution:
  bash: {mode: model-choice, lifetime: task, timeout: 15m}
subagents: [reviewer]
`)
	writeHarnessFile(t, dir, ".zenloop/agents/reviewer.md", `---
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
			if !policy.ModelChoosesLifetime || policy.Lifetime != work.SessionLifetime {
				t.Fatalf("default Bash policy=%+v", policy)
			}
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
	writeHarnessFile(t, dir, ".zenloop/config.yaml", "tools: [bash]\nexecution: {bash: {mode: model-choice, timeout: 4s}}\n")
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
	writeHarnessFile(t, dir, ".zenloop/config.yaml", "tools: [bash]\nexecution: {bash: {mode: background-only, timeout: 1ns}}\n")
	op, err := reloadForTest(ctx, session)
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
	bash := session.Definition().Tools[0]
	policy := tool.Execution(bash)
	if policy.Mode != tool.BackgroundOnly || !policy.ModelChoosesLifetime || policy.Timeout != time.Nanosecond {
		t.Fatalf("new policy=%+v", policy)
	}
	registry, err := tool.NewRegistry([]tool.Tool{bash})
	if err != nil {
		t.Fatal(err)
	}
	defs, err := registry.ResolveDefinitions(tool.DescriptionContext{Context: ctx})
	if err != nil || len(defs) != 1 {
		t.Fatalf("updated definitions=%v err=%v", defs, err)
	}
	props := defs[0].Parameters().String()
	if defs[0].Name() != "bash" || strings.Contains(props, `"background"`) || !strings.Contains(props, `"lifetime"`) ||
		!strings.Contains(defs[0].Description(), "Returns a work handle immediately") ||
		strings.Contains(defs[0].Description(), "Set background to true") {
		t.Fatalf("updated Bash definition=%q %s", defs[0].Description(), props)
	}
	if err := os.WriteFile(filepath.Join(dir, "release"), []byte("go"), 0600); err != nil {
		t.Fatal(err)
	}
	text, err := job.Wait(ctx)
	if err != nil || !strings.Contains(string(text.Data), "old result") {
		t.Fatalf("admitted execution changed: %v %v", text, err)
	}
	if err := session.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
}
