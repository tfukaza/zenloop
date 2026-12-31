package sdk_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/background"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"

	"github.com/tfukaza/zenloop/sdk/internal/integration/testkit"
)

// assignChild prepares the named child of an idle parent and starts its first
// task with instruction as a host-supervised assignment, as a workflow runner
// does. The child's result is recorded even before the parent starts.
func assignChild(t *testing.T, parent *sdk.Session, name, instruction string) (*sdk.Session, *sdk.TestRun) {
	t.Helper()
	children, err := parent.PrepareChildren(sdk.SpawnRequest{Name: name})
	if err != nil {
		t.Fatal(err)
	}
	task, err := children[0].StartRunForTest(sdk.UserMessage{Text: instruction})
	if err != nil {
		t.Fatal(err)
	}
	return children[0], task
}

// spawnedChild returns the only direct child of parent created from the named
// recipe, which a model spawned, and the task that spawn started.
func spawnedChild(t *testing.T, parent *sdk.Session, name string) (*sdk.Session, *sdk.TestRun) {
	t.Helper()
	var found []*sdk.Session
	for _, snapshot := range parent.Agents() {
		if child, ok := parent.Agent(snapshot.ID); ok && snapshot.Name == name && snapshot.ParentID == parent.ID() {
			found = append(found, child)
		}
	}
	if len(found) != 1 {
		t.Fatalf("want one spawned %q child, found %d", name, len(found))
	}
	// A session's Tasks include its descendants' tasks.
	var own []*sdk.TestRun
	for _, task := range sdk.RunSlotForTest(found[0]) {
		if task.AgentID() == found[0].ID() {
			own = append(own, task)
		}
	}
	if len(own) != 1 {
		t.Fatalf("want the spawned %q child to have one task, found %d", name, len(own))
	}
	return found[0], own[0]
}

// latestToolResult returns the first result in the request's latest tool message.
func latestToolResult(t *testing.T, r model.Request) model.ToolResult {
	t.Helper()
	for i := r.Messages().Len() - 1; i >= 0; i-- {
		if results := r.Messages().At(i).ToolResults(); results.Len() > 0 {
			return results.At(0)
		}
	}
	t.Error("request has no tool result")
	return model.ToolResult{}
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
	return testkit.Spec("metadata_probe")
}

func (p *preparationProbe) Execute(tool.Context, json.RawMessage) (tool.Result, error) {
	p.executions.Add(1)
	return tool.Result{}, errors.New("child tool must not execute")
}

func TestSubagentDefinitionGraphs(t *testing.T) {
	for _, shape := range []string{"direct", "nested", "self", "mutual", "shared", "branch-local names", "case-sensitive names"} {
		t.Run(shape, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			root, a, b, leaf := testkit.ChildDefinition("root"), testkit.ChildDefinition("reviewer"), testkit.ChildDefinition("tester"), testkit.ChildDefinition("worker")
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
				other := testkit.ChildDefinition("worker")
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
				node.Parameters.Model = testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) {
					forbidden.Add(1)
					return model.Response{}, errors.New("model must not run during preparation")
				})
				rejectPrompt := func(sdk.PromptContext) (string, error) {
					forbidden.Add(1)
					return "", errors.New("callback must not run during preparation")
				}
				node.Callbacks = sdk.AgentCallbacks{
					SystemPrompt: rejectPrompt,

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
			if len(session.Agents()) != 1 || session.Snapshot().Status != sdk.AgentUnassigned || session.History().Len() != 0 || len(sdk.RunSlotForTest(session)) != 0 {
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
	child := testkit.ChildDefinition("reviewer")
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
	root := testkit.ChildDefinition("root")
	root.Subagents = []*sdk.Agent{child}
	root.Callbacks.SystemPrompt = func(ctx sdk.PromptContext) (string, error) { check(ctx.Agent.Subagents); return "ROOT PROMPT", nil }
	root.Tools = []tool.Tool{tooltest.Fixture{Spec: testkit.Spec("inspect"), Fn: func(ctx tool.Context, _ json.RawMessage) (json.RawMessage, error) {
		check(ctx.Agent.Subagents)
		return tool.Text("inspected"), nil
	}}}
	root.Parameters.Model = testkit.ModelFunc(func(_ context.Context, req model.Request) (model.Response, error) {
		calls++
		sections, err := testkit.PromptSections(req.SystemPrompt())
		if err != nil {
			return model.Response{}, err
		}
		if strings.TrimSpace(sections["system-prompt"]) != "ROOT PROMPT" || strings.Contains(req.SystemPrompt(), "PRIVATE CHILD PROMPT") || strings.Contains(req.SystemPrompt(), "Child-only skill") || req.Tools().Len() != 2 || req.Tools().At(0).Name() != "inspect" || req.Tools().At(1).Name() != "spawn_agent" {
			return model.Response{}, fmt.Errorf("declarations changed model capabilities: %+v", req)
		}
		switch calls {
		case 1:
			return testkit.Batch(testkit.Call("inspect", "inspect")), nil
		case 2:
			results := req.Messages().At(req.Messages().Len() - 1).ToolResults()
			if results.Len() != 1 || (results.At(0).HasError()) || testkit.ResultText(results.At(0)) != "inspected" {
				return model.Response{}, fmt.Errorf("root tool result: %+v", results)
			}
			return testkit.Completion("done"), nil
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
	root.Subagents[0] = testkit.ChildDefinition("replacement")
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

func TestHostForkHasIndependentHistoryAndStartsExplicitly(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	agent := testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(_ context.Context, req model.Request) (model.Response, error) {
		last := req.Messages().At(req.Messages().Len() - 1).Text()
		return testkit.Completion("answer to " + last), nil
	})}})
	run := func(agent *sdk.Session, input string) {
		t.Helper()
		task, err := agent.StartRunForTest(sdk.UserMessage{Text: input})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := task.Wait(ctx); err != nil {
			t.Fatal(err)
		}
	}
	run(agent, "original")
	fork, err := agent.Fork()
	if err != nil {
		t.Fatal(err)
	}
	if fork.ID() == agent.ID() || fork.Snapshot().ParentID != agent.ID() || fork.History().Len() != 2 {
		t.Fatal("fork did not inherit conversation under a new identity")
	}
	run(agent, "parent follow-up")
	if fork.History().Len() != 2 {
		t.Fatal("parent assignment changed or started the idle fork")
	}
	if err := fork.EditContext(ctx, func(edit sdk.ContextEditContext) error {
		_, err := edit.Editor.AppendUser("fork-only edit")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	run(fork, "child follow-up")
	if fork.History().Len() != 5 || fork.History().At(2).Text() != "fork-only edit" ||
		agent.History().At(2).Text() != "parent follow-up" {
		t.Fatal("fork and parent histories did not diverge independently")
	}
}

func TestModelForkUsesCompleteToolBoundary(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	fixture := tooltest.Fixture{Spec: testkit.Spec("echo")}
	agent := testkit.MustSession(t, sdk.Agent{Tools: []tool.Tool{fixture, sdk.ForkAgentTool()}, Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(_ context.Context, req model.Request) (model.Response, error) {
		msg := req.Messages()
		if msg.At(msg.Len()-1).Text() == "child assignment" {
			if msg.Len() != 4 || msg.At(1).ToolCalls().At(0).Name() != "echo" ||
				msg.At(2).ToolResults().At(0).Name() != "echo" {
				return model.Response{}, errors.New("fork did not end at the complete tool batch")
			}
			return testkit.Completion("fork result"), nil
		}
		switch msg.Len() {
		case 1:
			return testkit.Batch(forkTestCall("earlier", "echo", "{}")), nil
		case 3:
			return testkit.Batch(forkTestCall("fork", "fork_agent", `{"instruction":"child assignment"}`), forkTestCall("sibling", "echo", "{}")), nil
		default:
			return testkit.Completion("parent result"), nil
		}
	})}})
	if err := agent.Start("parent assignment"); err != nil {
		t.Fatal(err)
	}
	if err := agent.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	agents := agent.Agents()
	if len(agents) != 2 {
		t.Fatalf("expected a fork, got %+v", agents)
	}
	child, ok := agent.Agent(agents[1].ID)
	if !ok || child.History().Len() != 5 || child.History().At(4).Text() != "fork result" {
		if !ok {
			t.Fatal("missing child")
		}
		for _, task := range sdk.RunSlotForTest(child) {
			result, err := task.Wait(ctx)
			t.Logf("task=%+v error=%v", result, err)
		}
		for _, message := range child.History().All() {
			t.Logf("message %s %q", message.Role(), message.Text())
		}
		t.Fatal("fork did not finish from the expected history")
	}
	parent := agent.History()
	if parent.At(4).ToolResults().Len() != 2 || parent.At(4).ToolResults().At(1).Name() != "echo" {
		t.Fatal("parent lost tool results")
	}
}

func forkTestCall(id, name, args string) model.ToolCall {
	return model.NewToolCall(model.ToolCallInput{ID: id, Name: name, Arguments: json.RawMessage(args)})
}

func TestModelSpawnsAndWaitsForChildWithoutDuplicatedResult(t *testing.T) {
	var calls atomic.Int32
	child := &sdk.Agent{Name: "reviewer", Description: "Review", Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) {
		return testkit.Completion("child result"), nil
	})}}
	s := testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		switch calls.Add(1) {
		case 1:
			return testkit.Batch(model.NewToolCall(model.ToolCallInput{ID: "spawn", Name: "spawn_agent", Arguments: json.RawMessage(`{"name":"reviewer","instruction":"review"}`)})), nil
		case 2:
			var ack struct {
				AgentID string `json:"agent_id"`
			}
			if err := json.Unmarshal([]byte(r.Messages().At(2).ToolResults().At(0).Data().String()), &ack); err != nil || ack.AgentID == "" {
				t.Errorf("launch ack: %+v", r.Messages().At(2))
				return testkit.Completion("bad"), nil
			}
			args, _ := json.Marshal(map[string]string{"agent_id": ack.AgentID})
			return testkit.Batch(model.NewToolCall(model.ToolCallInput{ID: "wait", Name: "wait_agent", Arguments: args})), nil
		case 3:
			count := 0
			for _, m := range r.Messages().All() {
				if strings.Contains(m.Text(), "<background-result") {
					count++
				}
				for _, v := range m.ToolResults().All() {
					if strings.Contains(testkit.ResultText(v), "child result") {
						t.Error("result duplicated in control output")
					}
				}
			}
			if count != 1 {
				t.Errorf("result messages=%d", count)
			}
			return testkit.Completion("reviewed"), nil
		default:
			t.Error("unexpected continuation")
			return testkit.Completion("bad"), nil
		}
	})}, Tools: background.BackgroundTools(), Subagents: []*sdk.Agent{child}})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	task, err := startTask(s, "go")
	if err != nil {
		t.Fatal(err)
	}
	result, err := task.Wait(ctx)
	if err != nil || result.Text != "reviewed" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if err = s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 3 {
		t.Fatal("extra requests")
	}
}
