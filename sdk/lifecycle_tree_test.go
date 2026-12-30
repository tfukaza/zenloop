package sdk_test

import (
	"context"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tracing"
)

// lifecycleTree is one session whose recipes are root → {branch → leaf, sibling}.
// Every model is scripted, the broker can be held or failed per agent, and
// session spans are recorded. It must be used inside a synctest bubble.
type lifecycleTree struct {
	t                           *testing.T
	ctx                         context.Context
	root, branch, leaf, sibling *sdk.Session
	branchTask, leafTask        *sdk.Task
	models                      map[string]*scriptedModel
	hooks                       *inboxHooks
	sink                        messaging.Agent
	spans                       *runtimeTraceRecorder
	transcripts                 string
}

func openLifecycleTree(t *testing.T) *lifecycleTree {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)
	tree := &lifecycleTree{t: t, ctx: ctx, models: make(map[string]*scriptedModel), hooks: new(inboxHooks), spans: new(runtimeTraceRecorder), transcripts: t.TempDir()}
	for _, name := range []string{"root", "branch", "leaf", "sibling"} {
		tree.models[name] = newScriptedModel(t, name)
	}
	base := lifecycleBroker(t)
	var err error
	if tree.sink, err = base.Register(ctx, "sink"); err != nil {
		t.Fatal(err)
	}
	provider, err := tracing.NewProvider(tracing.Config{Processors: []tracing.Processor{tree.spans}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := provider.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})
	leaf := &sdk.Agent{Name: "leaf", Description: "leaf", Parameters: agentctx.AgentParameters{Model: tree.models["leaf"]}}
	branch := &sdk.Agent{Name: "branch", Description: "branch", Parameters: agentctx.AgentParameters{Model: tree.models["branch"]}, Tools: []tool.Tool{heldTool(t)}, Subagents: []*sdk.Agent{leaf}}
	sibling := &sdk.Agent{Name: "sibling", Description: "sibling", Parameters: agentctx.AgentParameters{Model: tree.models["sibling"]}}
	tree.root, err = sdk.NewSession(t.Context(), &sdk.Agent{
		Parameters: agentctx.AgentParameters{Model: tree.models["root"]},
		Tools:      []tool.Tool{heldTool(t)},
		Subagents:  []*sdk.Agent{branch, sibling},
	}, sdk.SessionConfig{WorkingDir: t.TempDir(), TranscriptDir: tree.transcripts, Messaging: hookedBroker{Broker: base, hooks: tree.hooks}, Tracing: provider})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tree.root.Close(context.Background()) })
	return tree
}

// newPreparedTree prepares every child under a root that has not started.
func newPreparedTree(t *testing.T) *lifecycleTree {
	t.Helper()
	tree := openLifecycleTree(t)
	children, err := tree.root.Spawn(sdk.SpawnRequest{Name: "branch", Instruction: "work"}, sdk.SpawnRequest{Name: "sibling", Instruction: "work"})
	if err != nil {
		t.Fatal(err)
	}
	tree.branch, tree.sibling = children[0], children[1]
	leaves, err := tree.branch.Spawn(sdk.SpawnRequest{Name: "leaf", Instruction: "work"})
	if err != nil {
		t.Fatal(err)
	}
	tree.leaf = leaves[0]
	return tree
}

// newRunningTree leaves the root and sibling idle after completed tasks and the
// branch and leaf inside the given model calls: the branch's model spawned the
// leaf, then both reached their final step.
func newRunningTree(t *testing.T, branchStep, leafStep modelStep) *lifecycleTree {
	t.Helper()
	tree := openLifecycleTree(t)
	ctx := tree.ctx
	tree.models["root"].then(replies("ready"), receiving(t, replies("noted"), "<background-result", "sibling"))
	tree.models["sibling"].then(replies("ok"))
	tree.models["branch"].then(callsTool("spawn_agent", map[string]string{"name": "leaf", "instruction": "work"}), branchStep)
	tree.models["leaf"].then(leafStep)
	start := func(a *sdk.Session, text string) *sdk.Task {
		task, err := a.StartInputTask(sdk.UserMessage{Text: text})
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	if _, err := start(tree.root, "begin").Wait(ctx); err != nil {
		t.Fatal(err)
	}
	children, err := tree.root.Spawn(sdk.SpawnRequest{Name: "branch", Instruction: "work"}, sdk.SpawnRequest{Name: "sibling", Instruction: "work"})
	if err != nil {
		t.Fatal(err)
	}
	tree.branch, tree.sibling = children[0], children[1]
	if _, err := start(tree.sibling, "work").Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if err := tree.root.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	tree.branchTask = start(tree.branch, "work")
	synctest.Wait()
	for _, snapshot := range tree.branch.Agents() {
		if snapshot.Name == "leaf" {
			tree.leaf, _ = tree.branch.Agent(snapshot.ID)
		}
	}
	if tree.leaf == nil || len(tree.leaf.Tasks()) != 1 {
		t.Fatal("the branch's model did not start the leaf")
	}
	tree.leafTask = tree.leaf.Tasks()[0]
	return tree
}

func (tree *lifecycleTree) transcript(a *sdk.Session) string {
	return filepath.Join(tree.transcripts, tree.root.ID(), a.ID()+".jsonl")
}

// settle waits for the runtime to go quiet and requires every model to have
// made exactly its scripted calls.
func (tree *lifecycleTree) settle() {
	tree.t.Helper()
	synctest.Wait()
	for _, scripted := range tree.models {
		scripted.settled()
	}
}

// expectRootNotice scripts the root task that reports a child's ended task.
func (tree *lifecycleTree) expectRootNotice(fragments ...string) {
	tree.models["root"].then(receiving(tree.t, replies("noted"), append([]string{"<background-result"}, fragments...)...))
}

func doneClosed(a *sdk.Session) bool {
	select {
	case <-a.Done():
		return true
	default:
		return false
	}
}
