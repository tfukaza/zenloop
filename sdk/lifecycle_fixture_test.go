package sdk_test

import (
	"bufio"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"
	"github.com/tfukaza/zenloop/sdk/tracing"

	"github.com/tfukaza/zenloop/sdk/internal/integration/testkit"
)

// heldTool returns a background tool named hold that runs until canceled.
func heldTool(t *testing.T) tool.Tool {
	t.Helper()
	held, err := tool.WithExecution(tooltest.Fixture{Spec: testkit.Spec("hold"), Fn: func(c tool.Context, _ json.RawMessage) (json.RawMessage, error) {
		<-c.Done()
		return nil, c.Err()
	}}, tool.ExecutionOptions{Mode: tool.BackgroundOnly})
	if err != nil {
		t.Fatal(err)
	}
	return held
}

// transcriptText returns every string recorded in a transcript file, joined by
// newlines, without depending on the record schema.
func transcriptText(t *testing.T, path string) string {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var text strings.Builder
	var collect func(any)
	collect = func(value any) {
		switch v := value.(type) {
		case string:
			text.WriteString(v)
			text.WriteByte('\n')
		case []any:
			for _, item := range v {
				collect(item)
			}
		case map[string]any:
			for _, item := range v {
				collect(item)
			}
		}
	}
	lines := bufio.NewScanner(file)
	lines.Buffer(nil, 1<<20)
	for lines.Scan() {
		var record any
		if err := json.Unmarshal(lines.Bytes(), &record); err != nil {
			t.Fatalf("transcript %s: %v", path, err)
		}
		collect(record)
	}
	if err := lines.Err(); err != nil {
		t.Fatal(err)
	}
	return text.String()
}

// sessionSpanOutcomes returns the outcome of every ended session span of the agent.
func sessionSpanOutcomes(records *testkit.RuntimeTraceRecorder, agentID string) []string {
	records.Mu.Lock()
	defer records.Mu.Unlock()
	var outcomes []string
	for _, span := range records.Ends {
		if span.Kind == tracing.KindSession && span.Name == agentID {
			outcomes = append(outcomes, span.Result.Outcome)
		}
	}
	return outcomes
}

// lifecycleTree is one session whose recipes are root → {branch → leaf, sibling}.
// Every model is scripted, the broker can be held or failed per agent, and
// session spans are recorded. It must be used inside a synctest bubble.
type lifecycleTree struct {
	t                           *testing.T
	ctx                         context.Context
	root, branch, leaf, sibling *sdk.Session
	branchTask, leafTask        *sdk.TestRun
	models                      map[string]*testkit.ScriptedModel
	hooks                       *testkit.InboxHooks
	sink                        messaging.Agent
	spans                       *testkit.RuntimeTraceRecorder
	transcripts                 string
}

func openLifecycleTree(t *testing.T, logger *slog.Logger) *lifecycleTree {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)
	tree := &lifecycleTree{t: t, ctx: ctx, models: make(map[string]*testkit.ScriptedModel), hooks: new(testkit.InboxHooks), spans: new(testkit.RuntimeTraceRecorder), transcripts: t.TempDir()}
	for _, name := range []string{"root", "branch", "leaf", "sibling"} {
		tree.models[name] = testkit.NewScriptedModel(t, name)
	}
	base := testkit.LifecycleBroker(t)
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
	}, sdk.SessionConfig{Logger: logger, WorkingDir: t.TempDir(), TranscriptDir: tree.transcripts, Messaging: testkit.HookedBroker{Broker: base, Hooks: tree.hooks}, Tracing: provider})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tree.root.Close(context.Background()) })
	return tree
}

// newPreparedTree prepares every child under a root that has not started.
func newPreparedTree(t *testing.T, logger *slog.Logger) *lifecycleTree {
	t.Helper()
	tree := openLifecycleTree(t, logger)
	children, err := tree.root.PrepareChildren(sdk.SpawnRequest{Name: "branch", Instruction: "work"}, sdk.SpawnRequest{Name: "sibling", Instruction: "work"})
	if err != nil {
		t.Fatal(err)
	}
	tree.branch, tree.sibling = children[0], children[1]
	leaves, err := tree.branch.PrepareChildren(sdk.SpawnRequest{Name: "leaf", Instruction: "work"})
	if err != nil {
		t.Fatal(err)
	}
	tree.leaf = leaves[0]
	return tree
}

// newRunningTree leaves the root and sibling idle after completed tasks and the
// branch and leaf inside the given model calls: the branch's model spawned the
// leaf, then both reached their final step.
func newRunningTree(t *testing.T, branchStep, leafStep testkit.ModelStep) *lifecycleTree {
	t.Helper()
	tree := openLifecycleTree(t, nil)
	ctx := tree.ctx
	tree.models["root"].Then(testkit.Replies("ready"), testkit.Receiving(t, testkit.Replies("noted"), "<background-result", "sibling"))
	tree.models["sibling"].Then(testkit.Replies("ok"))
	tree.models["branch"].Then(testkit.CallsTool("spawn_agent", map[string]string{"name": "leaf", "instruction": "work"}), branchStep)
	tree.models["leaf"].Then(leafStep)
	start := func(a *sdk.Session, text string) *sdk.TestRun {
		task, err := a.StartRunForTest(sdk.UserMessage{Text: text})
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	if _, err := start(tree.root, "begin").Wait(ctx); err != nil {
		t.Fatal(err)
	}
	children, err := tree.root.PrepareChildren(sdk.SpawnRequest{Name: "branch", Instruction: "work"}, sdk.SpawnRequest{Name: "sibling", Instruction: "work"})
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
	if tree.leaf == nil || len(sdk.RunSlotForTest(tree.leaf)) != 1 {
		t.Fatal("the branch's model did not start the leaf")
	}
	tree.leafTask = sdk.RunSlotForTest(tree.leaf)[0]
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
		scripted.Settled()
	}
}

// expectRootNotice scripts the root task that reports a child's ended task.
func (tree *lifecycleTree) expectRootNotice(fragments ...string) {
	tree.models["root"].Then(testkit.Receiving(tree.t, testkit.Replies("noted"), append([]string{"<background-result"}, fragments...)...))
}

func doneClosed(a *sdk.Session) bool {
	select {
	case <-a.Done():
		return true
	default:
		return false
	}
}
