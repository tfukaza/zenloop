package sdk_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/tool/tooltest"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/tool"
)

func childDefinition(name string) *sdk.Agent {
	return &sdk.Agent{Name: name, Description: "Description of " + name, Parameters: agentctx.AgentParameters{
		Model: modelFunc(func(context.Context, model.Request) (model.Response, error) {
			return model.Response{}, errors.New("child model must not run")
		}),
	}}
}

type preparationProbe struct {
	calls      atomic.Int32
	executions atomic.Int32
	cancel     context.CancelFunc
}

func (p *preparationProbe) Definition() tool.Definition {
	if p.calls.Add(1) > 1 {
		p.cancel()
	}
	return spec("metadata_probe")
}
func (p *preparationProbe) Execute(ctx tool.Context, raw json.RawMessage) (tool.Result, error) {
	data, err := p.executeObject(ctx, raw)
	return tool.Result{Data: data}, err
}
func (p *preparationProbe) executeObject(tool.Context, json.RawMessage) (json.RawMessage, error) {
	p.executions.Add(1)
	return nil, errors.New("child tool must not execute")
}

func TestSubagentDefinitionGraphs(t *testing.T) {
	for _, shape := range []string{"direct", "nested", "self", "mutual", "shared", "branch-local names", "case-sensitive names"} {
		t.Run(shape, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			root, a, b, leaf := childDefinition("root"), childDefinition("reviewer"), childDefinition("tester"), childDefinition("worker")
			nodes := []*sdk.Agent{root, a, b}
			root.Subagents = []*sdk.Agent{a, b}
			switch shape {
			case "nested":
				root.Subagents = []*sdk.Agent{a}
				a.Subagents = []*sdk.Agent{b}
			case "self":
				root.Subagents = []*sdk.Agent{root}
				nodes = []*sdk.Agent{root}
			case "mutual":
				root.Subagents = []*sdk.Agent{a}
				a.Subagents = []*sdk.Agent{root}
				nodes = []*sdk.Agent{root, a}
			case "shared":
				a.Subagents = []*sdk.Agent{leaf}
				b.Subagents = []*sdk.Agent{leaf}
				nodes = append(nodes, leaf)
			case "branch-local names":
				other := childDefinition("worker")
				a.Subagents = []*sdk.Agent{leaf}
				b.Subagents = []*sdk.Agent{other}
				nodes = append(nodes, leaf, other)
			case "case-sensitive names":
				b.Name = "Reviewer"
			}
			want := make([]agentctx.SubagentInfo, len(root.Subagents))
			for i, child := range root.Subagents {
				want[i] = agentctx.SubagentInfo{Name: child.Name, Description: child.Description}
			}
			var forbidden atomic.Int32
			var probes []*preparationProbe
			for _, node := range nodes {
				probe := &preparationProbe{cancel: cancel}
				probes = append(probes, probe)
				node.Tools = []tool.Tool{probe}
				node.Parameters.Model = modelFunc(func(context.Context, model.Request) (model.Response, error) {
					forbidden.Add(1)
					return model.Response{}, errors.New("model must not run during preparation")
				})
				rejectPrompt := func(sdk.PromptContext) (string, error) {
					forbidden.Add(1)
					return "", errors.New("callback must not run during preparation")
				}
				node.Callbacks = sdk.AgentCallbacks{
					SystemPrompt:   rejectPrompt,
					SystemMetadata: rejectPrompt,

					PrepareContext: func(sdk.ModelCallContext) (sdk.ContextPreparation, error) {
						forbidden.Add(1)
						return sdk.ContextPreparation{}, errors.New("context callback must not run")
					},
					BeforeModel: []sdk.BeforeModelCallback{func(sdk.ModelRequestContext) error {
						forbidden.Add(1)
						return errors.New("model callback must not run")
					}},
				}
			}
			session, err := sdk.NewSession(ctx, root, sdk.SessionConfig{WorkingDir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = session.Close(context.Background()) })
			if got := session.Subagents(); !reflect.DeepEqual(got, want) {
				t.Fatalf("direct children: %+v; want %+v", got, want)
			}
			if len(session.Agents()) != 1 || session.Snapshot().Status != sdk.AgentIdle || session.History().Len() != 0 || len(session.Tasks()) != 0 {
				t.Fatal("declaration created runtime child work")
			}
			if forbidden.Load() != 0 {
				t.Fatal("preparation invoked runtime behavior")
			}
			for _, probe := range probes {
				if probe.executions.Load() != 0 {
					t.Fatal("preparation executed a tool")
				}
				if probe.calls.Load() != 1 {
					t.Fatalf("metadata prepared %d times", probe.calls.Load())
				}
			}
		})
	}
}

func TestSubagentMetadataSnapshotsAndRootRun(t *testing.T) {
	child := childDefinition("reviewer")
	child.Parameters.SystemPrompt = "PRIVATE CHILD PROMPT"
	child.Skills = []skill.Definition{{Name: "child-skill", Description: "Child-only skill", Path: "missing/SKILL.md"}}
	wanted := []agentctx.SubagentInfo{{Name: "reviewer", Description: child.Description}}
	check := func(infos []agentctx.SubagentInfo) {
		if !reflect.DeepEqual(infos, wanted) {
			t.Errorf("metadata: %+v; want %+v", infos, wanted)
		}
		if len(infos) > 0 {
			infos[0] = agentctx.SubagentInfo{Name: "changed", Description: "changed"}
		}
	}
	calls := 0
	root := childDefinition("root")
	root.Subagents = []*sdk.Agent{child}
	root.Callbacks.SystemPrompt = func(ctx sdk.PromptContext) (string, error) { check(ctx.Agent.Subagents); return "ROOT PROMPT", nil }
	root.Tools = []tool.Tool{tooltest.Fixture{Spec: spec("inspect"), Fn: func(ctx tool.Context, _ json.RawMessage) (json.RawMessage, error) {
		check(ctx.Agent.Subagents)
		return tool.Text("inspected"), nil
	}}}
	root.Parameters.Model = modelFunc(func(_ context.Context, req model.Request) (model.Response, error) {
		calls++
		sections, err := promptSections(req.SystemPrompt())
		if err != nil {
			return model.Response{}, err
		}
		if strings.TrimSpace(sections["system-prompt"]) != "ROOT PROMPT" || strings.Contains(req.SystemPrompt(), "PRIVATE CHILD PROMPT") || strings.Contains(req.SystemPrompt(), "Child-only skill") || req.Tools().Len() != 2 || req.Tools().At(0).Name() != "inspect" || req.Tools().At(1).Name() != "spawn_agent" {
			return model.Response{}, fmt.Errorf("declarations changed model capabilities: %+v", req)
		}
		switch calls {
		case 1:
			return batch(call("inspect", "inspect")), nil
		case 2:
			results := req.Messages().At(req.Messages().Len() - 1).ToolResults()
			if results.Len() != 1 || (results.At(0).HasError()) || resultText(results.At(0)) != "inspected" {
				return model.Response{}, fmt.Errorf("root tool result: %+v", results)
			}
			return completion("done"), nil
		default:
			return model.Response{}, errors.New("extra model request")
		}
	})
	dir := t.TempDir()
	session, err := sdk.NewSession(t.Context(), root, sdk.SessionConfig{WorkingDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close(context.Background()) })
	check(session.Subagents())
	check(session.Snapshot().Subagents)
	check(session.Agents()[0].Subagents)
	if !reflect.DeepEqual(session.Subagents(), wanted) {
		t.Fatal("inspection leaked mutable metadata")
	}
	child.Name = "updated"
	child.Description = "Updated description"
	root.Subagents[0] = childDefinition("replacement")
	result, err := runSession(session, t.Context(), "task")
	if err != nil || result.Text != "done" || calls != 2 {
		t.Fatalf("root run: %+v, %v; calls %d", result, err, calls)
	}
	if !reflect.DeepEqual(session.Subagents(), wanted) || len(session.Agents()) != 1 {
		t.Fatal("source or callback mutation changed declaration/roster")
	}
	second, err := sdk.NewSession(t.Context(), root, sdk.SessionConfig{WorkingDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = second.Close(context.Background()) })
	if got := second.Subagents(); len(got) != 1 || got[0].Name != "replacement" {
		t.Fatalf("new session did not capture new selection: %+v", got)
	}
}

func TestSubagentDefinitionValidation(t *testing.T) {
	for _, tc := range []struct {
		name     string
		change   func(*sdk.Agent)
		offender string
	}{
		{"nil child", func(b *sdk.Agent) { b.Subagents = append(b.Subagents, nil) }, "bad"},
		{"blank name", func(b *sdk.Agent) { b.Name = " \t" }, "parent"},
		{"blank description", func(b *sdk.Agent) { b.Description = "\n" }, "parent"},
		{"duplicate sibling name", func(b *sdk.Agent) { b.Subagents = append(b.Subagents, childDefinition("parent")) }, "bad"},
		{"duplicate sibling reference", func(b *sdk.Agent) { b.Subagents = append(b.Subagents, b.Subagents[0]) }, "bad"},
		{"missing model", func(b *sdk.Agent) { b.Parameters.Model = nil }, "bad"},
		{"negative model calls", func(b *sdk.Agent) { b.Parameters.MaxModelCalls = -1 }, "bad"},
		{"negative tool concurrency", func(b *sdk.Agent) { b.Parameters.MaxConcurrentTools = -1 }, "bad"},
		{"negative model timeout", func(b *sdk.Agent) { b.Parameters.ModelTimeout = -1 }, "bad"},
		{"negative tool timeout", func(b *sdk.Agent) { b.Parameters.ToolTimeout = -1 }, "bad"},
		{"invalid tool schema", func(b *sdk.Agent) {
			d := spec("broken")
			d.Parameters["properties"] = false
			b.Tools = []tool.Tool{tooltest.Fixture{Spec: d}}
		}, "bad"},
		{"duplicate tools", func(b *sdk.Agent) {
			b.Tools = []tool.Tool{tooltest.Fixture{Spec: spec("same")}, tooltest.Fixture{Spec: spec("same")}}
		}, "bad"},
		{"invalid skill metadata", func(b *sdk.Agent) {
			b.Skills = []skill.Definition{{Name: "example", Description: "", Path: "skills/example/SKILL.md"}}
		}, "bad"},
		{"duplicate skill loader", func(b *sdk.Agent) {
			b.Skills = []skill.Definition{{Name: "example", Description: "Example", Path: "skills/example/SKILL.md"}}
			b.Tools = []tool.Tool{tooltest.Fixture{Spec: spec("load_skill")}}
		}, "bad"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, parent, bad := childDefinition("root"), childDefinition("parent"), childDefinition("bad")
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
			root := childDefinition("root")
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
	root, child := childDefinition("root"), childDefinition("canceling-child")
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

func (c cancelingDefinition) Definition() tool.Definition { c.cancel(); return spec("cancel") }
func (t cancelingDefinition) Execute(ctx tool.Context, raw json.RawMessage) (tool.Result, error) {
	data, err := t.executeObject(ctx, raw)
	return tool.Result{Data: data}, err
}
func (cancelingDefinition) executeObject(tool.Context, json.RawMessage) (json.RawMessage, error) {
	return nil, errors.New("must not execute")
}
