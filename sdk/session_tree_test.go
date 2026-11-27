package sdk_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tracing"
)

func treeSession(t *testing.T, root *sdk.Agent, providers ...*tracing.Provider) *sdk.Session {
	t.Helper()
	cfg := sdk.SessionConfig{WorkingDir: t.TempDir()}
	if len(providers) > 0 {
		cfg.Tracing = providers[0]
	}
	s, err := sdk.NewSession(t.Context(), root, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := s.Close(ctx); err != nil {
			t.Errorf("close tree: %v", err)
		}
	})
	return s
}

func treeRequestText(r model.Request) string {
	var out strings.Builder
	for i := 0; i < r.Messages().Len(); i++ {
		out.WriteString(r.Messages().At(i).Text())
		out.WriteByte('\n')
	}
	return out.String()
}

func TestPreparedSessionTreeWaitsForEveryChild(t *testing.T) {
	for _, first := range []int{0, 1} {
		for _, failing := range []bool{false, true} {
			t.Run(fmt.Sprintf("first=%d/failure=%t", first, failing), func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				var calls [2]atomic.Int32
				var rootCalls atomic.Int32
				started := [2]chan struct{}{make(chan struct{}), make(chan struct{})}
				release := [2]chan struct{}{make(chan struct{}), make(chan struct{})}
				outputs := [2]string{"risk-review-marker", "validation-review-marker"}
				childErr := errors.New("validation-review-failure")
				var recipes []*sdk.Agent
				for i := range 2 {
					recipes = append(recipes, &sdk.Agent{Name: fmt.Sprintf("reviewer%d", i), Description: "Review one aspect", Parameters: agentctx.AgentParameters{Model: modelFunc(func(c context.Context, r model.Request) (model.Response, error) {
						if n := calls[i].Add(1); n != 1 {
							t.Errorf("child %d received unexpected call %d", i, n)
							return completion("unexpected"), nil
						}
						if got := treeRequestText(r); !strings.Contains(got, fmt.Sprintf("assignment%d", i)) || strings.Contains(got, "rejected instruction") {
							t.Errorf("child %d instruction: %s", i, got)
						}
						close(started[i])
						select {
						case <-release[i]:
						case <-c.Done():
							return model.Response{}, c.Err()
						}
						if failing && i == 1 {
							return model.Response{}, childErr
						}
						return completion(outputs[i]), nil
					})}})
				}
				waits := make(chan tracing.Event, 1)
				provider := traceEvents(t, []func(traceObservation){func(c traceObservation) {
					if c.Event.Kind == "task.child_wait" {
						select {
						case waits <- c.Event:
						default:
							t.Error("extra child wait event")
						}
					}
				}})
				root := treeSession(t, &sdk.Agent{Subagents: recipes, Parameters: agentctx.AgentParameters{Model: modelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
					rootCalls.Add(1)
					text := treeRequestText(r)
					secondOutput := outputs[1]
					if failing {
						secondOutput = childErr.Error()
					}
					left, right := strings.Index(text, outputs[0]), strings.Index(text, secondOutput)
					if left < 0 || right < left || !strings.Contains(text, "summarize reviews") {
						t.Errorf("root ran without ordered child results and instruction: %s", text)
					}
					return completion("consolidated answer"), nil
				})}}, provider)
				children, err := root.Spawn(sdk.SpawnRequest{Name: "reviewer0", Instruction: "assignment0"}, sdk.SpawnRequest{Name: "reviewer1", Instruction: "assignment1"})
				if err != nil {
					t.Fatal(err)
				}
				if err := children[0].Start("rejected instruction"); !errors.Is(err, sdk.ErrParentNotStarted) {
					t.Fatalf("child before parent: %v", err)
				}
				if rootCalls.Load() != 0 || calls[0].Load() != 0 || calls[1].Load() != 0 {
					t.Fatal("preparing a tree invoked a model")
				}
				if err := root.Start("summarize reviews"); err != nil {
					t.Fatal(err)
				}
				awaitSignal(t, started[0], "first reviewer started")
				awaitSignal(t, started[1], "second reviewer started before either finishes")
				waitCtx, stopWait := context.WithCancel(ctx)
				stopWait()
				if _, err := root.Wait(waitCtx); !errors.Is(err, context.Canceled) {
					t.Fatalf("canceled waiter: %v", err)
				}
				close(release[first])
				_, err = children[first].Wait(ctx)
				if failing && first == 1 {
					if !errors.Is(err, childErr) {
						t.Fatalf("failed reviewer: %v", err)
					}
				} else if err != nil {
					t.Fatal(err)
				}
				if rootCalls.Load() != 0 {
					t.Fatal("root ran while another reviewer was blocked")
				}
				close(release[1-first])
				for range 2 {
					result, err := root.Wait(ctx)
					if err != nil || result.Text != "consolidated answer" {
						t.Fatalf("root result: %q, %v", result.Text, err)
					}
				}
				select {
				case event := <-waits:
					value, ok := event.Measurements["task.child_wait.duration"]
					if !ok || value < 0 || event.Attributes["agent_id"] != root.ID() || event.Attributes["task_id"] == "" || event.Context.TraceID == "" || event.Context.SpanID == "" {
						t.Fatalf("child wait record=%#v", event)
					}
				default:
					t.Fatal("root completed without child wait diagnostic")
				}
				select {
				case <-waits:
					t.Fatal("duplicate child wait diagnostic")
				default:
				}

				if rootCalls.Load() != 1 || calls[0].Load() != 1 || calls[1].Load() != 1 {
					t.Fatalf("model calls: root=%d children=%d,%d", rootCalls.Load(), calls[0].Load(), calls[1].Load())
				}
			})
		}
	}
}

func TestPreparedSessionTreeRecursesWithoutRestartingCompletedChildren(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var leafCalls, childCalls, rootCalls, unusedCalls atomic.Int32
	leaf := &sdk.Agent{Name: "leaf", Description: "Leaf review", Parameters: agentctx.AgentParameters{Model: modelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		leafCalls.Add(1)
		if !strings.Contains(treeRequestText(r), "leaf assignment") {
			t.Error("leaf lost stored assignment")
		}
		return completion("leaf output"), nil
	})}}
	child := &sdk.Agent{Name: "child", Description: "Intermediate review", Subagents: []*sdk.Agent{leaf}, Parameters: agentctx.AgentParameters{Model: modelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		childCalls.Add(1)
		if text := treeRequestText(r); !strings.Contains(text, "leaf output") || !strings.Contains(text, "child assignment") {
			t.Errorf("intermediate model ran without leaf: %s", text)
		}
		return completion("child output"), nil
	})}}
	unused := &sdk.Agent{Name: "unused", Description: "Must not be instantiated", Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) {
		unusedCalls.Add(1)
		return completion("unexpected unused output"), nil
	})}}
	root := treeSession(t, &sdk.Agent{Subagents: []*sdk.Agent{child, unused}, Parameters: agentctx.AgentParameters{Model: modelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		n := rootCalls.Add(1)
		if text := treeRequestText(r); !strings.Contains(text, "child output") {
			t.Errorf("root ran without intermediate result: %s", text)
		}
		return completion(fmt.Sprintf("root answer %d", n)), nil
	})}})
	if _, err := root.Wait(ctx); !errors.Is(err, sdk.ErrNotStarted) {
		t.Fatalf("never-started root wait: %v", err)
	}
	children, err := root.Spawn(sdk.SpawnRequest{Name: "child", Instruction: "child assignment"})
	if err != nil {
		t.Fatal(err)
	}
	leaves, err := children[0].Spawn(sdk.SpawnRequest{Name: "leaf", Instruction: "leaf assignment"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := leaves[0].Wait(ctx); !errors.Is(err, sdk.ErrNotStarted) {
		t.Fatalf("never-started leaf wait: %v", err)
	}
	for i, instruction := range []string{"initial summary", "root followup"} {
		if err := root.Start(instruction); err != nil {
			t.Fatal(err)
		}
		result, err := root.Wait(ctx)
		if want := fmt.Sprintf("root answer %d", i+1); err != nil || result.Text != want {
			t.Fatalf("root result: %q, %v; want %q", result.Text, err, want)
		}
	}
	if leafCalls.Load() != 1 || childCalls.Load() != 1 || rootCalls.Load() != 2 || unusedCalls.Load() != 0 {
		t.Fatalf("model calls: root=%d intermediate=%d leaf=%d unused=%d", rootCalls.Load(), childCalls.Load(), leafCalls.Load(), unusedCalls.Load())
	}
}

func TestPreparedSessionTreeAdmissionIsAtomic(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var childCalls atomic.Int32
	reviewer := &sdk.Agent{Name: "reviewer", Description: "Review", Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) {
		childCalls.Add(1)
		return completion("reviewed"), nil
	})}}
	root := treeSession(t, &sdk.Agent{Subagents: []*sdk.Agent{reviewer}, Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) {
		return completion("summary"), nil
	})}})
	for _, requests := range [][]sdk.SpawnRequest{
		nil,
		{{Name: "reviewer", Instruction: "valid"}, {Name: "missing", Instruction: "invalid"}},
	} {
		children, err := root.Spawn(requests...)
		if err == nil || len(children) != 0 || len(root.Agents()) != 1 {
			t.Fatalf("failed batch published children: children=%d roster=%d err=%v", len(children), len(root.Agents()), err)
		}
	}
	children, err := root.Spawn(sdk.SpawnRequest{Name: "reviewer", Instruction: "first"}, sdk.SpawnRequest{Name: "reviewer", Instruction: "second"})
	if err != nil {
		t.Fatal(err)
	}
	if children[0].ID() == children[1].ID() {
		t.Fatal("repeated recipe name reused a conversation")
	}
	if err := root.SetWorkLimits(sdk.WorkLimits{MaxSubagentTasks: 1}); err != nil {
		t.Fatal(err)
	}
	if err := root.Start("summarize"); !errors.Is(err, sdk.ErrWorkCapacity) {
		t.Fatalf("insufficient batch capacity: %v", err)
	}
	for _, conversation := range append([]*sdk.Session{root}, children...) {
		if conversation.History().Len() != 0 || len(conversation.Tasks()) != 0 {
			t.Fatal("rejected start changed conversation")
		}
		if _, err := conversation.Wait(ctx); !errors.Is(err, sdk.ErrNotStarted) {
			t.Fatalf("rejected start changed admission state: %v", err)
		}
	}
	if childCalls.Load() != 0 {
		t.Fatal("rejected start invoked a reviewer")
	}
	if err := root.SetWorkLimits(sdk.WorkLimits{MaxSubagentTasks: 2}); err != nil {
		t.Fatal(err)
	}
	if err := root.Start("summarize"); err != nil {
		t.Fatal(err)
	}
	if result, err := root.Wait(ctx); err != nil || result.Text != "summary" || childCalls.Load() != 2 {
		t.Fatalf("recovery after rejection: result=%q calls=%d err=%v", result.Text, childCalls.Load(), err)
	}
}

func TestPreparedChildShutdownSignalsFollowSubtreeLifetime(t *testing.T) {
	for _, shutdown := range []string{"root close", "child delete"} {
		t.Run(shutdown, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			reviewer := childDefinition("reviewer")
			reviewer.Parameters.Model = modelFunc(func(context.Context, model.Request) (model.Response, error) {
				t.Error("shutdown of a prepared child must not invoke its model")
				return completion("unexpected child response"), nil
			})
			root := treeSession(t, &sdk.Agent{Subagents: []*sdk.Agent{reviewer}, Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) {
				t.Error("shutdown of a prepared tree must not invoke a model")
				return completion("unexpected"), nil
			})}})
			children, err := root.Spawn(sdk.SpawnRequest{Name: "reviewer", Instruction: "review"})
			if err != nil {
				t.Fatal(err)
			}
			child := children[0]
			subscription, err := child.Observe(ctx)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(subscription.Close)
			done := child.Done()
			switch shutdown {
			case "root close":
				err = root.Close(ctx)
			case "child delete":
				err = child.Delete(ctx)
			}
			if err != nil {
				t.Fatal(err)
			}
			select {
			case <-done:
			case <-ctx.Done():
				t.Fatal("previously issued child Done channel did not close")
			}
			if err := child.WaitClosed(ctx); err != nil {
				t.Fatalf("child shutdown wait: %v", err)
			}
			if !child.Closed() {
				t.Fatal("terminated child still reports open admission")
			}
			for {
				select {
				case _, open := <-subscription.Changed:
					if !open {
						return
					}
				case <-ctx.Done():
					t.Fatal("terminated child's observer remains open")
				}
			}
		})
	}
}

func TestPreparedChildClosePreservesRunningSibling(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	started := [2]chan struct{}{make(chan struct{}), make(chan struct{})}
	releaseSibling := make(chan struct{})
	var siblingCanceled atomic.Bool
	var rootCalls atomic.Int32
	var reviewers []*sdk.Agent
	for i := range 2 {
		reviewers = append(reviewers, &sdk.Agent{Name: fmt.Sprintf("reviewer%d", i), Description: "Review", Parameters: agentctx.AgentParameters{Model: modelFunc(func(c context.Context, _ model.Request) (model.Response, error) {
			close(started[i])
			if i == 0 {
				<-c.Done()
				return model.Response{}, c.Err()
			}
			select {
			case <-releaseSibling:
				return completion("surviving sibling review"), nil
			case <-c.Done():
				siblingCanceled.Store(true)
				return model.Response{}, c.Err()
			}
		})}})
	}
	root := treeSession(t, &sdk.Agent{Subagents: reviewers, Parameters: agentctx.AgentParameters{Model: modelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		rootCalls.Add(1)
		text := treeRequestText(r)
		if !strings.Contains(text, "canceled") || !strings.Contains(text, "surviving sibling review") {
			t.Errorf("parent summary lacks terminal reviews: %s", text)
		}
		return completion("summary with one canceled review"), nil
	})}})
	children, err := root.Spawn(sdk.SpawnRequest{Name: "reviewer0", Instruction: "cancel this"}, sdk.SpawnRequest{Name: "reviewer1", Instruction: "finish this"})
	if err != nil {
		t.Fatal(err)
	}
	if err := root.Start("summarize both"); err != nil {
		t.Fatal(err)
	}
	awaitSignal(t, started[0], "cancelable child running")
	awaitSignal(t, started[1], "surviving child running")
	if err := children[0].Close(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := children[0].Wait(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("closed child's task result: %v", err)
	}
	if root.Closed() || children[1].Closed() || siblingCanceled.Load() || rootCalls.Load() != 0 {
		t.Fatal("child close affected sibling/parent or released parent too soon")
	}
	if _, err := root.Files().Stat("."); err != nil {
		t.Fatalf("child close invalidated shared filesystem: %v", err)
	}
	close(releaseSibling)
	if result, err := root.Wait(ctx); err != nil || result.Text != "summary with one canceled review" {
		t.Fatalf("parent result after child close: %q %v", result.Text, err)
	}
	if siblingCanceled.Load() || rootCalls.Load() != 1 {
		t.Fatalf("sibling canceled=%v root calls=%d", siblingCanceled.Load(), rootCalls.Load())
	}
}
