package sdk_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/tracing"
)

// A cleanup failure is reported by the agent that failed, by every ancestor
// whose shutdown includes it, and by the session, but not by unrelated agents.
// A session span ends with an error when its own cleanup or that of a
// descendant ended by the same Close or Delete failed. An ancestor ended later
// keeps its own clean outcome.
func TestCleanupFailureReachesTheEndedSubtreeAndTheSession(t *testing.T) {
	failure := errors.New("leaf unregister failed")
	for _, tc := range []struct {
		ending      string
		failedSpans []string
	}{
		{"leaf close", []string{"leaf"}},
		{"leaf delete", []string{"leaf"}},
		{"branch close", []string{"leaf", "branch"}},
		{"branch delete", []string{"leaf", "branch"}},
		{"root close", []string{"leaf", "branch", "root"}},
		{"root delete", []string{"leaf", "branch", "root"}},
	} {
		ending := tc.ending
		t.Run(ending, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				tree := newPreparedTree(t)
				ctx := tree.ctx
				tree.hooks.failUnregister(tree.leaf.ID(), failure)
				reports := func(label string, err error, want bool) {
					t.Helper()
					if errors.Is(err, failure) != want || (!want && err != nil) {
						t.Errorf("%s: %v, want failure=%v", label, err, want)
					}
				}
				switch ending {
				case "leaf close":
					reports("leaf close", tree.leaf.Close(ctx), true)
					reports("sibling close", tree.sibling.Close(ctx), false)
					reports("branch close", tree.branch.Close(ctx), true)
				case "branch close":
					reports("branch close", tree.branch.Close(ctx), true)
					reports("leaf after branch close", tree.leaf.WaitClosed(ctx), true)
					reports("sibling close", tree.sibling.Close(ctx), false)
				case "leaf delete":
					reports("leaf delete", tree.leaf.Delete(ctx), true)
					reports("repeated leaf delete", tree.leaf.Delete(ctx), true)
					reports("branch idle after leaf deletion", tree.branch.WaitIdle(ctx), true)
					reports("root idle after leaf deletion", tree.root.WaitIdle(ctx), true)
					reports("sibling idle after leaf deletion", tree.sibling.WaitIdle(ctx), false)
				case "branch delete":
					reports("branch delete", tree.branch.Delete(ctx), true)
					reports("repeated branch delete", tree.branch.Delete(ctx), true)
					reports("root idle after branch deletion", tree.root.WaitIdle(ctx), true)
				case "root delete":
					reports("root delete", tree.root.Delete(ctx), true)
				}
				reports("root close", tree.root.Close(ctx), true)
				reports("leaf after session close", tree.leaf.WaitClosed(ctx), true)
				reports("branch after session close", tree.branch.WaitClosed(ctx), true)
				reports("sibling after session close", tree.sibling.WaitClosed(ctx), false)
				reports("repeated root close", tree.root.Close(ctx), true)
				for name, a := range map[string]*sdk.Session{"leaf": tree.leaf, "branch": tree.branch, "sibling": tree.sibling, "root": tree.root} {
					want := tracing.OutcomeSuccess
					if slices.Contains(tc.failedSpans, name) {
						want = tracing.OutcomeError
					}
					if outcomes := sessionSpanOutcomes(tree.spans, a.ID()); !reflect.DeepEqual(outcomes, []string{want}) {
						t.Errorf("%s: session span ended with %q, want one %s", name, outcomes, want)
					}
				}
				tree.settle()
			})
		})
	}
}

// Session shutdown records the outcome of the work it cancels, a background
// tool and a descendant's task alike, in history and in the transcript file
// before that file is closed.
func TestRootCloseRecordsCanceledWork(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tree := newRunningTree(t, blocksUntilCanceled, blocksUntilCanceled)
		run, err := tree.root.StartTool("hold", json.RawMessage(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if err := tree.root.Close(tree.ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := run.Wait(tree.ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("background tool: %v", err)
		}
		recorded := func(a *sdk.Session, id string) {
			t.Helper()
			requireRecordedOnce(t, tree, a, id)
		}
		recorded(tree.root, run.ID())
		recorded(tree.root, tree.branchTask.ID())
		recorded(tree.branch, tree.leafTask.ID())
		tree.settle()
	})
}

// requireRecordedOnce fails unless the canceled result of the given task or
// tool run appears exactly once in the agent's history and transcript file.
func requireRecordedOnce(t *testing.T, tree *lifecycleTree, a *sdk.Session, id string) {
	t.Helper()
	result := `<background-result id="` + id + `"`
	var history strings.Builder
	for _, message := range a.History().All() {
		history.WriteString(message.Text())
	}
	for where, text := range map[string]string{"history": history.String(), "transcript": transcriptText(t, tree.transcript(a))} {
		at := strings.Index(text, result)
		if strings.Count(text, result) != 1 || !strings.Contains(text[at:], "<status>canceled</status>") {
			t.Errorf("%s of %s records the canceled result of %s %d times, want once", where, a.ID(), id, strings.Count(text, result))
		}
	}
}

// Closing a child records the work that the close cancels, in its history and
// its transcript file, and the later session shutdown does not record it again.
func TestChildCloseRecordsCanceledWorkOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tree := newRunningTree(t, blocksUntilCanceled, blocksUntilCanceled)
		tree.expectRootNotice("canceled")
		run, err := tree.branch.StartTool("hold", json.RawMessage(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if err := tree.branch.Close(tree.ctx); err != nil {
			t.Fatal(err)
		}
		requireRecordedOnce(t, tree, tree.branch, run.ID())
		requireRecordedOnce(t, tree, tree.branch, tree.leafTask.ID())
		synctest.Wait()
		if err := tree.root.Close(tree.ctx); err != nil {
			t.Fatal(err)
		}
		requireRecordedOnce(t, tree, tree.branch, run.ID())
		requireRecordedOnce(t, tree, tree.branch, tree.leafTask.ID())
		requireRecordedOnce(t, tree, tree.root, tree.branchTask.ID())
		tree.settle()
	})
}

// One cleanup failure is reported once by each waiter it reaches, and a waiter
// keeps returning the same error after the session has closed.
func TestCleanupFailureIsReportedOnce(t *testing.T) {
	failure := errors.New("leaf unregister failed")
	for _, ending := range []string{"leaf close", "leaf delete"} {
		t.Run(ending, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				tree := newPreparedTree(t)
				ctx := tree.ctx
				tree.hooks.failUnregister(tree.leaf.ID(), failure)
				counts := map[string]int{}
				if ending == "leaf close" {
					counts["leaf close"] = occurrences(tree.leaf.Close(ctx), failure)
				} else {
					counts["leaf delete"] = occurrences(tree.leaf.Delete(ctx), failure)
				}
				counts["branch close"] = occurrences(tree.branch.Close(ctx), failure)
				counts["root close"] = occurrences(tree.root.Close(ctx), failure)
				counts["leaf after session close"] = occurrences(tree.leaf.WaitClosed(ctx), failure)
				counts["branch after session close"] = occurrences(tree.branch.WaitClosed(ctx), failure)
				counts["repeated root close"] = occurrences(tree.root.Close(ctx), failure)
				for waiter, count := range counts {
					if count != 1 {
						t.Errorf("%s reports the failure %d times, want once", waiter, count)
					}
				}
				tree.settle()
			})
		})
	}
}

// Idle and result waits report deletion cleanup failures and never a close
// cleanup failure; a close failure belongs to Close and WaitClosed. The rule is
// the same for a child as for the root.
func TestWaitErrorsReportDeletionCleanupOnly(t *testing.T) {
	failure := errors.New("leaf unregister failed")
	for _, ending := range []string{"leaf close", "leaf delete"} {
		t.Run(ending, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newStateHarness(t, "wait errors", false)
				ctx, root := h.ctx, h.root
				h.models["root"].then(replies("ready"))
				h.models["worker"].then(replies("worker result"))
				worker := h.prepare(root, "worker")
				if _, err := h.start(root, "go").Wait(ctx); err != nil {
					t.Fatal(err)
				}
				leaf := h.prepare(worker, "leaf")
				h.hooks.failUnregister(leaf.ID(), failure)
				deletion := ending == "leaf delete"
				if deletion {
					if err := leaf.Delete(ctx); !errors.Is(err, failure) {
						t.Fatalf("leaf delete: %v", err)
					}
				} else if err := leaf.Close(ctx); !errors.Is(err, failure) {
					t.Fatalf("leaf close: %v", err)
				}
				for name, a := range map[string]*sdk.Session{"worker": worker, "root": root} {
					if err := a.WaitIdle(ctx); errors.Is(err, failure) != deletion || (!deletion && err != nil) {
						t.Errorf("%s idle wait: %v, want failure=%v", name, err, deletion)
					}
					result, err := a.Wait(ctx)
					if errors.Is(err, failure) != deletion || (!deletion && (err != nil || result.Text == "")) {
						t.Errorf("%s result wait: %q %v, want failure=%v", name, result.Text, err, deletion)
					}
				}
				if err := worker.Close(ctx); !errors.Is(err, failure) {
					t.Errorf("worker close after a descendant's cleanup failure: %v", err)
				}
				if err := root.Close(ctx); !errors.Is(err, failure) {
					t.Errorf("session close after a descendant's cleanup failure: %v", err)
				}
				for _, scripted := range h.models {
					scripted.settled()
				}
			})
		})
	}
}

// The last checkpoint of a deleted agent records the deleted status.
func TestDeleteCheckpointsTheDeletedStatus(t *testing.T) {
	var mu sync.Mutex
	status := make(map[string]sdk.AgentStatus)
	root, err := sdk.NewSession(t.Context(), &sdk.Agent{
		Parameters: agentctx.AgentParameters{Model: newScriptedModel(t, "root")},
		Subagents:  []*sdk.Agent{{Name: "worker", Description: "worker", Parameters: agentctx.AgentParameters{Model: newScriptedModel(t, "worker")}}},
	}, sdk.SessionConfig{WorkingDir: t.TempDir(), Checkpoint: func(c sdk.Checkpoint) error {
		mu.Lock()
		defer mu.Unlock()
		if c.Agent != nil {
			status[c.Agent.ID] = c.Agent.Status
		}
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close(context.Background()) })
	children, err := root.Spawn(sdk.SpawnRequest{Name: "worker", Instruction: "work"})
	if err != nil {
		t.Fatal(err)
	}
	if err := children[0].Delete(t.Context()); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if got := status[children[0].ID()]; got != sdk.AgentDeleted {
		t.Fatalf("last checkpointed status of the deleted agent: %q", got)
	}
}

// A checkpoint sink that fails during a deletion is reported once by each waiter.
func TestDeletionCheckpointFailureIsReportedOnce(t *testing.T) {
	journalFull := errors.New("journal full")
	var failing atomic.Bool
	root, err := sdk.NewSession(t.Context(), &sdk.Agent{
		Parameters: agentctx.AgentParameters{Model: newScriptedModel(t, "root")},
		Subagents:  []*sdk.Agent{{Name: "worker", Description: "worker", Parameters: agentctx.AgentParameters{Model: newScriptedModel(t, "worker")}}},
	}, sdk.SessionConfig{WorkingDir: t.TempDir(), Checkpoint: func(sdk.Checkpoint) error {
		if failing.Load() {
			return journalFull
		}
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close(context.Background()) })
	children, err := root.Spawn(sdk.SpawnRequest{Name: "worker", Instruction: "work"})
	if err != nil {
		t.Fatal(err)
	}
	child, ctx := children[0], t.Context()
	failing.Store(true)
	for waiter, err := range map[string]error{
		"delete":             child.Delete(ctx),
		"root idle wait":     root.WaitIdle(ctx),
		"child closed wait":  child.WaitClosed(ctx),
		"session close":      root.Close(ctx),
		"repeated root wait": root.WaitClosed(ctx),
	} {
		if count := occurrences(err, journalFull); count != 1 {
			t.Errorf("%s reports the checkpoint failure %d times, want once: %v", waiter, count, err)
		}
	}
}

// slowSessionEnds records session span ends only after a pause, so a teardown
// that publishes its end before its span has ended is visible to the caller.
type slowSessionEnds struct {
	tracing.ProcessorBase
	mu    sync.Mutex
	ended []string
}

func (p *slowSessionEnds) OnSpanEnd(_ context.Context, s tracing.SpanSnapshot) {
	if s.Kind != tracing.KindSession {
		return
	}
	time.Sleep(time.Second)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.ended = append(p.ended, s.Name)
}

func (p *slowSessionEnds) hasEnded(id string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Contains(p.ended, id)
}

// A child's session span has ended by the time its Close or Delete returns.
func TestChildSessionSpanEndsBeforeTeardownReturns(t *testing.T) {
	for _, ending := range []string{"close", "delete"} {
		t.Run(ending, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				spans := new(slowSessionEnds)
				provider, err := tracing.NewProvider(tracing.Config{Processors: []tracing.Processor{spans}})
				if err != nil {
					t.Fatal(err)
				}
				root, err := sdk.NewSession(t.Context(), &sdk.Agent{
					Parameters: agentctx.AgentParameters{Model: newScriptedModel(t, "root")},
					Subagents:  []*sdk.Agent{{Name: "worker", Description: "worker", Parameters: agentctx.AgentParameters{Model: newScriptedModel(t, "worker")}}},
				}, sdk.SessionConfig{WorkingDir: t.TempDir(), Tracing: provider})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					_ = root.Close(context.Background())
					_ = provider.Shutdown(context.Background())
				})
				children, err := root.Spawn(sdk.SpawnRequest{Name: "worker", Instruction: "wait"})
				if err != nil {
					t.Fatal(err)
				}
				child := children[0]
				if ending == "close" {
					err = child.Close(t.Context())
				} else {
					err = child.Delete(t.Context())
				}
				if err != nil {
					t.Fatalf("child %s: %v", ending, err)
				}
				if !spans.hasEnded(child.ID()) {
					t.Fatalf("child %s returned before its session span ended", ending)
				}
			})
		})
	}
}
