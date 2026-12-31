package subagents_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"

	"github.com/tfukaza/zenloop/sdk/internal/integration/testkit"
)

func TestSubagentDefinitionValidation(t *testing.T) {
	for _, tc := range []struct {
		name     string
		change   func(*sdk.Agent)
		offender string
	}{
		{"nil child", func(b *sdk.Agent) { b.Subagents = append(b.Subagents, nil) }, "bad"},
		{"blank name", func(b *sdk.Agent) { b.Name = " \t" }, "parent"},
		{"blank description", func(b *sdk.Agent) { b.Description = "\n" }, "parent"},
		{"duplicate sibling name", func(b *sdk.Agent) { b.Subagents = append(b.Subagents, testkit.ChildDefinition("parent")) }, "bad"},
		{"duplicate sibling reference", func(b *sdk.Agent) { b.Subagents = append(b.Subagents, b.Subagents[0]) }, "bad"},
		{"missing model", func(b *sdk.Agent) { b.Parameters.Model = nil }, "bad"},
		{"negative model calls", func(b *sdk.Agent) { b.Parameters.MaxModelCalls = -1 }, "bad"},
		{"negative tool concurrency", func(b *sdk.Agent) { b.Parameters.MaxConcurrentTools = -1 }, "bad"},
		{"negative model timeout", func(b *sdk.Agent) { b.Parameters.ModelTimeout = -1 }, "bad"},
		{"negative tool timeout", func(b *sdk.Agent) { b.Parameters.ToolTimeout = -1 }, "bad"},
		{"invalid tool schema", func(b *sdk.Agent) {
			d := testkit.Spec("broken")
			d.Parameters["properties"] = false
			b.Tools = []tool.Tool{tooltest.Fixture{Spec: d}}
		}, "bad"},
		{"duplicate tools", func(b *sdk.Agent) {
			b.Tools = []tool.Tool{tooltest.Fixture{Spec: testkit.Spec("same")}, tooltest.Fixture{Spec: testkit.Spec("same")}}
		}, "bad"},
		{"invalid skill metadata", func(b *sdk.Agent) {
			b.Skills = []skill.Definition{{Name: "example", Description: "", Path: "skills/example/SKILL.md"}}
		}, "bad"},
		{"duplicate skill loader", func(b *sdk.Agent) {
			b.Skills = []skill.Definition{{Name: "example", Description: "Example", Path: "skills/example/SKILL.md"}}
			b.Tools = []tool.Tool{tooltest.Fixture{Spec: testkit.Spec("load_skill")}}
		}, "bad"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, parent, bad := testkit.ChildDefinition("root"), testkit.ChildDefinition("parent"), testkit.ChildDefinition("bad")
			root.Subagents = []*sdk.Agent{parent}
			parent.Subagents = []*sdk.Agent{bad}
			bad.Subagents = []*sdk.Agent{parent}
			tc.change(bad)
			transcript := t.TempDir()
			session, err := sdk.NewSession(t.Context(), root, sdk.SessionConfig{WorkingDir: t.TempDir(), TranscriptDir: transcript})
			if session != nil {
				_ = session.Close(context.Background())
				t.Fatal("invalid graph published a session")
			}
			var configErr *sdk.ConfigError
			if !errors.As(err, &configErr) || !strings.Contains(err.Error(), tc.offender) {
				t.Fatalf("error: %v; want ConfigError identifying %q", err, tc.offender)
			}
			entries, readErr := os.ReadDir(transcript)
			if readErr != nil || len(entries) != 0 {
				t.Fatalf("invalid graph created a transcript: %v, %v", entries, readErr)
			}
		})
	}
}

func TestRootSubagentMetadataRules(t *testing.T) {
	for _, field := range []string{"name", "description"} {
		t.Run(field, func(t *testing.T) {
			root := testkit.ChildDefinition("root")
			if field == "name" {
				root.Name = ""
			} else {
				root.Description = ""
			}
			session, err := sdk.NewSession(t.Context(), root, sdk.SessionConfig{WorkingDir: t.TempDir()})
			if err != nil {
				t.Fatalf("root-only metadata changed: %v", err)
			}
			_ = session.Close(context.Background())
			root.Subagents = []*sdk.Agent{root}
			if session, err := sdk.NewSession(t.Context(), root, sdk.SessionConfig{WorkingDir: t.TempDir()}); err == nil {
				_ = session.Close(context.Background())
				t.Fatal("memoized root bypassed child metadata validation")
			}
		})
	}
}

func TestCancellationDuringDefinitionPreparation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	root, child := testkit.ChildDefinition("root"), testkit.ChildDefinition("canceling-child")
	root.Subagents = []*sdk.Agent{child}
	child.Tools = []tool.Tool{cancelingDefinition{cancel: cancel}}
	session, err := sdk.NewSession(ctx, root, sdk.SessionConfig{WorkingDir: t.TempDir()})
	if session != nil {
		_ = session.Close(context.Background())
		t.Fatal("canceled preparation published a session")
	}
	var configErr *sdk.ConfigError
	if !errors.Is(err, context.Canceled) || !errors.As(err, &configErr) {
		t.Fatalf("construction: %v", err)
	}
}

type cancelingDefinition struct{ cancel context.CancelFunc }

func (c cancelingDefinition) Definition() tool.Definition { c.cancel(); return testkit.Spec("cancel") }

func (cancelingDefinition) Execute(tool.Context, json.RawMessage) (tool.Result, error) {
	return tool.Result{}, errors.New("must not execute")
}

func TestForkCheckpointFailureLeavesNoChild(t *testing.T) {
	want := errors.New("failed fork checkpoint")
	root, err := sdk.NewSession(t.Context(), &sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) {
		t.Error("unexpected inference")
		return testkit.Completion("unexpected"), nil
	})}}, sdk.SessionConfig{WorkingDir: t.TempDir(), Checkpoint: func(c sdk.Checkpoint) error {
		if len(c.CreatedAgents) != 0 {
			return want
		}
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close(context.Background())
	child, err := root.Fork()
	if child != nil || !errors.Is(err, want) || len(root.Agents()) != 1 {
		t.Fatalf("fork checkpoint failure published child or was lost: %v, %v", child, err)
	}
}

func TestSpawnToolCollisionFailsBeforeAdmission(t *testing.T) {
	m := testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) {
		t.Error("unexpected inference")
		return testkit.Completion("bad"), nil
	})
	_, err := sdk.NewSession(t.Context(), &sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}, Tools: []tool.Tool{tooltest.Fixture{Spec: testkit.Spec("spawn_agent")}}, Subagents: []*sdk.Agent{{Name: "child", Description: "child", Parameters: agentctx.AgentParameters{Model: m}}}}, sdk.SessionConfig{WorkingDir: t.TempDir()})
	if err == nil {
		t.Fatal("reserved collision accepted")
	}
}
