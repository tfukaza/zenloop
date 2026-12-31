package lifecycle_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"

	"github.com/tfukaza/zenloop/sdk/internal/integration/testkit"
)

func TestDeleteCancelsAndJoinsContextEditing(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	s := testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) {
		t.Error("unexpected inference")
		return testkit.Completion("unexpected"), nil
	})}})
	entered, canceled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	edited := make(chan error, 1)
	go func() {
		edited <- s.EditContext(ctx, func(c sdk.ContextEditContext) error {
			close(entered)
			<-c.Done()
			close(canceled)
			<-release
			return c.Err()
		})
	}()
	testkit.AwaitSignal(t, entered, "editor")
	expired, expire := context.WithCancel(ctx)
	expire()
	if err := s.Delete(expired); !errors.Is(err, context.Canceled) {
		t.Fatalf("deletion wait: %v", err)
	}
	testkit.AwaitSignal(t, canceled, "editor cancellation")
	deleted := make(chan error, 1)
	closed := make(chan error, 1)
	go func() { deleted <- s.Delete(ctx) }()
	go func() { closed <- s.Close(ctx) }()
	select {
	case err := <-deleted:
		t.Fatalf("deletion skipped editor: %v", err)
	default:
	}
	close(release)
	if err := testkit.AwaitError(t, edited, "editor exit"); !errors.Is(err, context.Canceled) {
		t.Fatalf("editor cancellation: %v", err)
	}
	if err := testkit.AwaitError(t, deleted, "agent deletion"); err != nil {
		t.Fatal(err)
	}
	if err := testkit.AwaitError(t, closed, "session close"); err != nil {
		t.Fatal(err)
	}
}

func TestChildRequiresRecordedParentResultBeforeShutdown(t *testing.T) {
	for _, test := range []struct {
		name         string
		action       agentctx.RunEndAction
		rejectReport bool
	}{
		{"delete", agentctx.RunEndDelete, false},
		{"close", agentctx.RunEndClose, false},
		{"checkpoint failure", agentctx.RunEndDelete, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			const answer = "final child answer"
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			rejected := errors.New("parent result checkpoint rejected")
			var rootID, childID string
			var recorded, deleted atomic.Bool
			childRecipe := &sdk.Agent{Name: "child", Description: "child", Parameters: agentctx.AgentParameters{
				RunEnd: test.action,
				Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) {
					return testkit.Completion(answer), nil
				}),
			}}
			root, err := sdk.NewSession(ctx, &sdk.Agent{Subagents: []*sdk.Agent{childRecipe}, Parameters: agentctx.AgentParameters{
				Model: testkit.ModelFunc(func(_ context.Context, request model.Request) (model.Response, error) {
					if !recorded.Load() || !strings.Contains(testkit.HistoryText(request.Messages()), answer) {
						t.Error("parent model called before recording the child result")
					}
					return testkit.Completion("acknowledged"), nil
				}),
			}}, sdk.SessionConfig{Checkpoint: func(change sdk.Checkpoint) error {
				if c := change.Context; c != nil && c.AgentID == rootID {
					for _, entry := range c.Messages {
						if strings.Contains(entry.Message.Text(), answer) {
							if test.rejectReport {
								return rejected
							}
							recorded.Store(true)
						}
					}
				}
				for _, id := range change.DeletedAgents {
					if id == childID {
						if !recorded.Load() {
							t.Error("child deleted before its parent result was committed")
						}
						deleted.Store(true)
					}
				}
				return nil
			}})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := root.Close(context.Background()); err != nil && !(test.rejectReport && errors.Is(err, rejected)) {
					t.Error(err)
				}
			})
			rootID = root.ID()
			children, err := root.PrepareChildren(sdk.SpawnRequest{Name: "child"})
			if err != nil {
				t.Fatal(err)
			}
			childID = children[0].ID()
			if err := children[0].Start(""); err != nil {
				t.Fatal(err)
			}
			if err := root.WaitIdle(ctx); err != nil {
				t.Fatal(err)
			}
			_, retained := root.Agent(childID)
			if test.rejectReport {
				if recorded.Load() || deleted.Load() || !retained || root.Snapshot().Status != sdk.AgentFailed {
					t.Fatalf("rejected delivery: status=%v recorded=%t deleted=%t retained=%t", root.Snapshot().Status, recorded.Load(), deleted.Load(), retained)
				}
				if err := children[0].Start("resume"); !errors.Is(err, sdk.ErrBusy) {
					t.Fatalf("retiring child admitted work: %v", err)
				}
				if err := root.Close(ctx); !errors.Is(err, rejected) {
					t.Fatalf("cleanup did not return the checkpoint error: %v", err)
				}
				return
			}
			if !recorded.Load() {
				t.Fatal("idle wait returned before parent recorded the child result")
			}
			if err := root.Start("review the child's result"); err != nil {
				t.Fatal(err)
			}
			if _, err := root.Wait(ctx); err != nil {
				t.Fatal(err)
			}
			if test.action == agentctx.RunEndClose {
				child := children[0]
				if !retained || deleted.Load() || child.Snapshot().Status != sdk.AgentClosed || child.History().Len() == 0 {
					t.Fatalf("auto-close lost the child or its history: %+v", child.Snapshot())
				}
			} else if !deleted.Load() || retained {
				t.Fatalf("auto-delete left the child in the roster: deleted=%t retained=%t", deleted.Load(), retained)
			}
		})
	}
}
