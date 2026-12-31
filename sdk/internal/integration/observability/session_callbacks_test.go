package observability_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/work"

	"github.com/tfukaza/zenloop/sdk/internal/integration/testkit"
)

func TestSessionCallbackScopeAndRegistrationOrder(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var order []string
	var closed []sdk.SessionCloseContext
	before := func(label string) sdk.BeforeTaskCallback {
		return func(sdk.TaskContext) error {
			order = append(order, label)
			return nil
		}
	}
	after := func(label string) sdk.AfterTaskCallback {
		return func(c sdk.TaskResultContext) {
			if c.Result.Text != "done" || c.Status != work.Completed || c.Err != nil {
				t.Errorf("unexpected outcome: %+v", c)
			}
			order = append(order, label)
		}
	}
	onClose := func(c sdk.SessionCloseContext) { closed = append(closed, c) }
	recipe := testkit.ChildDefinition("reviewer")
	recipe.Callbacks.BeforeTask = []sdk.BeforeTaskCallback{before("agent before")}
	recipe.Callbacks.AfterTask = []sdk.AfterTaskCallback{after("agent after")}
	recipe.Parameters.Model = testkit.ModelFunc(func(ctx context.Context, _ model.Request) (model.Response, error) {
		close(entered)
		select {
		case <-release:
			return testkit.Completion("done"), nil
		case <-ctx.Done():
			return model.Response{}, ctx.Err()
		}
	})
	root := testkit.OpenSession(t, &sdk.Agent{
		Parameters: agentctx.AgentParameters{Model: recipe.Parameters.Model},
		Subagents:  []*sdk.Agent{recipe},
	}, sdk.SessionConfig{Callbacks: sdk.SessionCallbacks{
		BeforeTask: []sdk.BeforeTaskCallback{before("root before")},
		AfterTask:  []sdk.AfterTaskCallback{after("root after")},
		AfterClose: []sdk.AfterCloseCallback{onClose},
	}})
	children, err := root.PrepareChildren(sdk.SpawnRequest{Name: "reviewer", Instruction: "review", RecordOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	child := children[0]
	_, err = child.RegisterCallbacks(sdk.SessionCallbacks{
		BeforeTask: []sdk.BeforeTaskCallback{before("child before")},
		AfterTask:  []sdk.AfterTaskCallback{after("child after")},
		AfterClose: []sdk.AfterCloseCallback{onClose},
	})
	if err != nil {
		t.Fatal(err)
	}
	unregister, err := root.RegisterCallbacks(sdk.SessionCallbacks{
		BeforeTask: []sdk.BeforeTaskCallback{before("temporary before")},
		AfterTask:  []sdk.AfterTaskCallback{after("temporary after")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(""); err != nil {
		t.Fatal(err)
	}
	testkit.AwaitSignal(t, entered, "child model entered")
	unregister()
	unregister()
	late := []sdk.AfterTaskCallback{after("late after")}
	if _, err := root.RegisterCallbacks(sdk.SessionCallbacks{AfterTask: late}); err != nil {
		t.Fatal(err)
	}
	late[0] = after("mutated")
	close(release)
	if _, err := child.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	want := []string{"agent before", "child before", "root before", "temporary before", "agent after", "child after", "root after", "late after"}
	if !slices.Equal(order, want) {
		t.Fatalf("callback order %v, want %v", order, want)
	}
	if err := child.Delete(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(closed) != 1 || closed[0].AgentID != child.ID() || !closed[0].Deleted || closed[0].Err != nil {
		t.Fatalf("close hooks after child deletion: %+v", closed)
	}
	if err := root.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(closed) != 2 || closed[1].AgentID != root.ID() || closed[1].Deleted || closed[1].Err != nil {
		t.Fatalf("close hooks after root close: %+v", closed)
	}
}

func TestTaskCallbacksObserveCheckpointFailure(t *testing.T) {
	failure := errors.New("task checkpoint failed")
	var outcomes []sdk.TaskResultContext
	observe := func(outcome sdk.TaskResultContext) { outcomes = append(outcomes, outcome) }
	s, err := sdk.NewSession(t.Context(), &sdk.Agent{
		Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) {
			return testkit.Completion("uncommitted"), nil
		})},
		Callbacks: sdk.AgentCallbacks{AfterTask: []sdk.AfterTaskCallback{observe}},
	}, sdk.SessionConfig{
		Callbacks: sdk.SessionCallbacks{AfterTask: []sdk.AfterTaskCallback{observe}},
		Checkpoint: func(checkpoint sdk.Checkpoint) error {
			if checkpoint.Agent != nil && checkpoint.Agent.RunStatus == work.Completed {
				return failure
			}
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(context.Background()); !errors.Is(err, failure) {
			t.Errorf("close error: %v", err)
		}
	})
	if err := s.Start("start"); err != nil {
		t.Fatal(err)
	}
	result, err := s.Wait(t.Context())
	if !errors.Is(err, failure) || result.Text != "" {
		t.Fatalf("task result: %+v, %v", result, err)
	}
	if len(outcomes) != 2 {
		t.Fatalf("callback outcomes: %+v", outcomes)
	}
	for _, outcome := range outcomes {
		if outcome.Status != work.Failed || !errors.Is(outcome.Err, failure) || outcome.Result.Text != "" {
			t.Errorf("callback observed different outcome: %+v", outcome)
		}
	}
}
