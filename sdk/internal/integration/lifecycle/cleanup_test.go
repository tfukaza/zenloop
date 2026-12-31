package lifecycle_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/tracing"

	"github.com/tfukaza/zenloop/sdk/internal/integration/testkit"
)

func TestDeleteCheckpointsTheSubtreeTogether(t *testing.T) {
	var mu sync.Mutex
	var deletions [][]string
	leaf := &sdk.Agent{Name: "leaf", Description: "leaf", Parameters: agentctx.AgentParameters{Model: testkit.NewScriptedModel(t, "leaf")}}
	worker := &sdk.Agent{Name: "worker", Description: "worker", Parameters: agentctx.AgentParameters{Model: testkit.NewScriptedModel(t, "worker")}, Subagents: []*sdk.Agent{leaf}}
	root, err := sdk.NewSession(t.Context(), &sdk.Agent{
		Parameters: agentctx.AgentParameters{Model: testkit.NewScriptedModel(t, "root")},
		Subagents:  []*sdk.Agent{worker},
	}, sdk.SessionConfig{WorkingDir: t.TempDir(), Checkpoint: func(c sdk.Checkpoint) error {
		mu.Lock()
		defer mu.Unlock()
		if len(c.DeletedAgents) > 0 {
			deletions = append(deletions, slices.Clone(c.DeletedAgents))
		}
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close(context.Background()) })
	children, err := root.PrepareChildren(sdk.SpawnRequest{Name: "worker", Instruction: "work"})
	if err != nil {
		t.Fatal(err)
	}
	leaves, err := children[0].PrepareChildren(sdk.SpawnRequest{Name: "leaf", Instruction: "work"})
	if err != nil {
		t.Fatal(err)
	}
	if err := children[0].Delete(t.Context()); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(deletions) != 1 || !slices.Equal(deletions[0], []string{children[0].ID(), leaves[0].ID()}) {
		t.Fatalf("deletion checkpoints: %v", deletions)
	}
}

// A checkpoint sink that fails during a deletion is reported once by each waiter.
func TestDeletionCheckpointFailureIsReportedOnce(t *testing.T) {
	journalFull := errors.New("journal full")
	var failing atomic.Bool
	root, err := sdk.NewSession(t.Context(), &sdk.Agent{
		Parameters: agentctx.AgentParameters{Model: testkit.NewScriptedModel(t, "root")},
		Subagents:  []*sdk.Agent{{Name: "worker", Description: "worker", Parameters: agentctx.AgentParameters{Model: testkit.NewScriptedModel(t, "worker")}}},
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
	children, err := root.PrepareChildren(sdk.SpawnRequest{Name: "worker", Instruction: "work"})
	if err != nil {
		t.Fatal(err)
	}
	child, ctx := children[0], t.Context()
	failing.Store(true)
	for waiter, err := range map[string]error{
		"delete":             child.Delete(ctx),
		"session close":      root.Close(ctx),
		"repeated root wait": root.WaitClosed(ctx),
	} {
		if count := testkit.Occurrences(err, journalFull); count != 1 {
			t.Errorf("%s reports the checkpoint failure %d times, want once: %v", waiter, count, err)
		}
	}
	if err := errors.Join(root.WaitIdle(ctx), child.WaitClosed(ctx), child.CleanupError()); err != nil {
		t.Fatalf("deleted child still carries a cleanup failure: %v", err)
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
					Parameters: agentctx.AgentParameters{Model: testkit.NewScriptedModel(t, "root")},
					Subagents:  []*sdk.Agent{{Name: "worker", Description: "worker", Parameters: agentctx.AgentParameters{Model: testkit.NewScriptedModel(t, "worker")}}},
				}, sdk.SessionConfig{WorkingDir: t.TempDir(), Tracing: provider})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					_ = root.Close(context.Background())
					_ = provider.Shutdown(context.Background())
				})
				children, err := root.PrepareChildren(sdk.SpawnRequest{Name: "worker", Instruction: "wait"})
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
