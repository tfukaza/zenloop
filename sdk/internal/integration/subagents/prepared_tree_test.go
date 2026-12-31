package subagents_test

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
	"github.com/tfukaza/zenloop/sdk/workflow"

	"github.com/tfukaza/zenloop/sdk/internal/integration/testkit"
)

func treeRequestText(r model.Request) string {
	var out strings.Builder
	for i := 0; i < r.Messages().Len(); i++ {
		out.WriteString(r.Messages().At(i).Text())
		out.WriteByte('\n')
	}
	return out.String()
}

func TestPreparedChildrenAndParentStartIndependently(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	childEntered, parentEntered := make(chan struct{}), make(chan struct{})
	releaseChild, releaseParent := make(chan struct{}), make(chan struct{})
	var parentCalls atomic.Int32
	reviewer := testkit.ChildDefinition("reviewer")
	reviewer.Parameters.Model = testkit.ModelFunc(func(ctx context.Context, req model.Request) (model.Response, error) {
		if !strings.Contains(treeRequestText(req), "first review") {
			t.Error("child lost prepared instruction")
		}
		close(childEntered)
		select {
		case <-releaseChild:
			return testkit.Completion("reviewed"), nil
		case <-ctx.Done():
			return model.Response{}, ctx.Err()
		}
	})
	root := testkit.OpenSession(t, &sdk.Agent{Subagents: []*sdk.Agent{reviewer}, Parameters: agentctx.AgentParameters{ResumeOnChildReply: new(false), Model: testkit.ModelFunc(func(ctx context.Context, req model.Request) (model.Response, error) {
		if parentCalls.Add(1) == 1 {
			close(parentEntered)
			select {
			case <-releaseParent:
			case <-ctx.Done():
				return model.Response{}, ctx.Err()
			}
		} else if !strings.Contains(treeRequestText(req), "reviewed") {
			t.Error("active parent continued without the child reply")
		}
		return testkit.Completion("parent finished"), nil
	})}}, sdk.SessionConfig{WorkingDir: t.TempDir()})
	children, err := root.PrepareChildren(
		sdk.SpawnRequest{Name: "reviewer", Instruction: "first review"},
		sdk.SpawnRequest{Name: "reviewer", Instruction: "unused"},
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := children[0].Start(""); err != nil {
		t.Fatal(err)
	}
	testkit.AwaitSignal(t, childEntered, "child running before the parent starts")
	if err := root.Start("independent work"); err != nil {
		t.Fatal(err)
	}
	testkit.AwaitSignal(t, parentEntered, "parent running while the child is still blocked")
	if status := children[1].Snapshot().State; status != sdk.AgentUnassigned {
		t.Fatalf("parent start launched another child: %s", status)
	}
	close(releaseChild)
	if _, err := children[0].Wait(ctx); err != nil {
		t.Fatal(err)
	}
	close(releaseParent)
	if _, err := root.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if parentCalls.Load() != 2 {
		t.Fatalf("active parent made %d model calls, want 2", parentCalls.Load())
	}
}

func TestHostStartsTeamLayersExplicitly(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var leafCalls, childCalls, rootCalls, unusedCalls atomic.Int32
	leaf := &sdk.Agent{Name: "leaf", Description: "Leaf review", Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		leafCalls.Add(1)
		if !strings.Contains(treeRequestText(r), "leaf assignment") {
			t.Error("leaf lost stored assignment")
		}
		return testkit.Completion("leaf output"), nil
	})}}
	child := &sdk.Agent{Name: "child", Description: "Intermediate review", Subagents: []*sdk.Agent{leaf}, Parameters: agentctx.AgentParameters{ResumeOnChildReply: new(false), Model: testkit.ModelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		childCalls.Add(1)
		if text := treeRequestText(r); !strings.Contains(text, "leaf output") || !strings.Contains(text, "child assignment") {
			t.Errorf("intermediate model ran without leaf: %s", text)
		}
		return testkit.Completion("child output"), nil
	})}}
	unused := &sdk.Agent{Name: "unused", Description: "Must not be instantiated", Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) {
		unusedCalls.Add(1)
		return testkit.Completion("unexpected unused output"), nil
	})}}
	root := testkit.OpenSession(t, &sdk.Agent{Subagents: []*sdk.Agent{child, unused}, Parameters: agentctx.AgentParameters{ResumeOnChildReply: new(false), Model: testkit.ModelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		n := rootCalls.Add(1)
		if text := treeRequestText(r); !strings.Contains(text, "child output") {
			t.Errorf("root ran without intermediate result: %s", text)
		}
		return testkit.Completion(fmt.Sprintf("root answer %d", n)), nil
	})}}, sdk.SessionConfig{WorkingDir: t.TempDir()})
	if _, err := root.Wait(ctx); !errors.Is(err, sdk.ErrNotStarted) {
		t.Fatalf("never-started root wait: %v", err)
	}
	children, err := root.PrepareChildren(sdk.SpawnRequest{Name: "child", Instruction: "child assignment"})
	if err != nil {
		t.Fatal(err)
	}
	leaves, err := children[0].PrepareChildren(sdk.SpawnRequest{Name: "leaf", Instruction: "leaf assignment"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := leaves[0].Wait(ctx); !errors.Is(err, sdk.ErrNotStarted) {
		t.Fatalf("never-started leaf wait: %v", err)
	}
	if err := workflow.StartTeam(ctx, children[0], leaves, "child assignment"); err != nil {
		t.Fatal(err)
	}
	if _, err := children[0].Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if err := root.WaitIdle(ctx); err != nil {
		t.Fatal(err)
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

func TestTeamReportsRespectExplicitStartOnReusedLead(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var calls atomic.Int32
	finalCall := make(chan struct{})
	reviewer := testkit.ChildDefinition("reviewer")
	reviewer.Parameters.Model = testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) {
		return testkit.Completion("review result"), nil
	})
	unrelated := testkit.ChildDefinition("unrelated")
	unrelated.Parameters.Model = testkit.ModelFunc(func(ctx context.Context, _ model.Request) (model.Response, error) {
		<-ctx.Done()
		return model.Response{}, ctx.Err()
	})
	lead := testkit.OpenSession(t, &sdk.Agent{
		Subagents: []*sdk.Agent{reviewer, unrelated},
		Parameters: agentctx.AgentParameters{ResumeOnChildReply: new(false), Model: testkit.ModelFunc(func(_ context.Context, req model.Request) (model.Response, error) {
			if calls.Add(1) == 2 {
				text := treeRequestText(req)
				if !strings.Contains(text, "summarize") || strings.Count(text, "review result") != 2 {
					t.Errorf("lead ran before the explicit start or missed a review: %s", text)
				}
				close(finalCall)
			}
			return testkit.Completion("lead answer"), nil
		})},
	}, sdk.SessionConfig{})
	if err := lead.Start("initialize"); err != nil {
		t.Fatal(err)
	}
	if _, err := lead.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	request := sdk.SpawnRequest{Name: "reviewer", Instruction: "review"}
	first, err := lead.PrepareChildren(request)
	if err != nil {
		t.Fatal(err)
	}
	if err := first[0].Start(""); err != nil {
		t.Fatal(err)
	}
	if err := lead.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 || !strings.Contains(testkit.HistoryText(lead.History()), "review result") {
		t.Fatal("the lead should record the report and remain idle")
	}
	background, err := lead.PrepareChildren(sdk.SpawnRequest{Name: "unrelated"})
	if err != nil {
		t.Fatal(err)
	}
	selected, err := lead.PrepareChildren(request)
	if err != nil {
		t.Fatal(err)
	}
	if err := background[0].Start("independent work"); err != nil {
		t.Fatal(err)
	}
	if err := workflow.StartTeam(ctx, lead, selected, "summarize"); err != nil {
		t.Fatal(err)
	}
	testkit.AwaitSignal(t, finalCall, "lead reached its next model call while an unrelated child runs")
	background[0].Stop()
	if _, err := lead.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	update, err := lead.Update(ctx, sdk.AgentUpdate{Parameters: sdk.AgentParametersUpdate{ResumeOnChildReply: new(true)}})
	if err != nil {
		t.Fatal(err)
	}
	if err := update.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	next, err := lead.PrepareChildren(request)
	if err != nil {
		t.Fatal(err)
	}
	if err := next[0].Start(""); err != nil {
		t.Fatal(err)
	}
	if err := lead.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 3 || strings.Count(testkit.HistoryText(lead.History()), "review result") != 3 {
		t.Fatal("the updated lead should record the report and resume")
	}
}

func TestSubagentLimitCountsRetainedInstances(t *testing.T) {
	ctx := t.Context()
	reviewer := testkit.ChildDefinition("reviewer")
	reviewer.Parameters.Model = testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) {
		return testkit.Completion("reviewed"), nil
	})
	root := testkit.OpenSession(t, &sdk.Agent{Subagents: []*sdk.Agent{reviewer}, Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) {
		return testkit.Completion("summary"), nil
	})}}, sdk.SessionConfig{WorkingDir: t.TempDir(), WorkLimits: sdk.WorkLimits{MaxSubagents: 1}})
	request := sdk.SpawnRequest{Name: "reviewer", Instruction: "review"}
	if children, err := root.PrepareChildren(request, request); !errors.Is(err, sdk.ErrWorkCapacity) || len(children) != 0 || len(root.Agents()) != 1 {
		t.Fatalf("oversized batch published children: %v %v", children, err)
	}
	children, err := root.PrepareChildren(request)
	if err != nil {
		t.Fatal(err)
	}
	child := children[0]
	if err := child.Start(""); err != nil {
		t.Fatal(err)
	}
	if _, err := child.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if err := root.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if err := child.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := root.Fork(); !errors.Is(err, sdk.ErrWorkCapacity) {
		t.Fatalf("closed child did not retain its place: %v", err)
	}
	if err := child.Delete(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := root.Fork(); err != nil {
		t.Fatalf("deletion did not make room for a fork: %v", err)
	}
}

func TestConcurrentChildCreationReservesSpace(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	gate := &testkit.GatedChildRegistration{
		Broker: testkit.LifecycleBroker(t), BlockAt: 4, Entered: make(chan struct{}),
		Canceled: make(chan struct{}), Release: make(chan struct{}),
	}
	branch := testkit.ChildDefinition("branch")
	branch.Subagents = []*sdk.Agent{testkit.ChildDefinition("leaf")}
	root := testkit.OpenSession(t, &sdk.Agent{Subagents: []*sdk.Agent{branch}, Parameters: branch.Parameters}, sdk.SessionConfig{
		Messaging: gate, WorkLimits: sdk.WorkLimits{MaxSubagents: 3},
	})
	defer close(gate.Release)
	branches, err := root.PrepareChildren(sdk.SpawnRequest{Name: "branch"}, sdk.SpawnRequest{Name: "branch"})
	if err != nil {
		t.Fatal(err)
	}
	first := make(chan error, 1)
	go func() {
		_, err := branches[0].PrepareChildren(sdk.SpawnRequest{Name: "leaf"})
		first <- err
	}()
	testkit.AwaitSignal(t, gate.Entered, "first leaf is initializing")
	if _, err := branches[1].PrepareChildren(sdk.SpawnRequest{Name: "leaf"}); !errors.Is(err, sdk.ErrWorkCapacity) {
		t.Fatalf("concurrent child creation exceeded quota: %v", err)
	}
	if registrations := gate.Calls.Load(); registrations != 4 {
		t.Fatalf("rejected child reached broker registration: %d", registrations)
	}
	gate.Release <- struct{}{}
	select {
	case err := <-first:
		if err != nil || len(root.Agents()) != 4 {
			t.Fatalf("reserved leaf did not publish: %v", err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

func TestPreparedChildShutdownSignalsFollowSubtreeLifetime(t *testing.T) {
	for _, shutdown := range []string{"root close", "child delete"} {
		t.Run(shutdown, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			reviewer := testkit.ChildDefinition("reviewer")
			reviewer.Parameters.Model = testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) {
				t.Error("shutdown of a prepared child must not invoke its model")
				return testkit.Completion("unexpected child response"), nil
			})
			root := testkit.OpenSession(t, &sdk.Agent{Subagents: []*sdk.Agent{reviewer}, Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) {
				t.Error("shutdown of a prepared tree must not invoke a model")
				return testkit.Completion("unexpected"), nil
			})}}, sdk.SessionConfig{WorkingDir: t.TempDir()})
			children, err := root.PrepareChildren(sdk.SpawnRequest{Name: "reviewer", Instruction: "review"})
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
		reviewers = append(reviewers, &sdk.Agent{Name: fmt.Sprintf("reviewer%d", i), Description: "Review", Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(c context.Context, _ model.Request) (model.Response, error) {
			close(started[i])
			if i == 0 {
				<-c.Done()
				return model.Response{}, c.Err()
			}
			select {
			case <-releaseSibling:
				return testkit.Completion("surviving sibling review"), nil
			case <-c.Done():
				siblingCanceled.Store(true)
				return model.Response{}, c.Err()
			}
		})}})
	}
	root := testkit.OpenSession(t, &sdk.Agent{Subagents: reviewers, Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		rootCalls.Add(1)
		text := treeRequestText(r)
		if strings.Contains(text, "<status>canceled</status>") || !strings.Contains(text, "surviving sibling review") {
			t.Errorf("parent summary lacks terminal reviews: %s", text)
		}
		return testkit.Completion("summary with one canceled review"), nil
	})}}, sdk.SessionConfig{WorkingDir: t.TempDir()})
	children, err := root.PrepareChildren(sdk.SpawnRequest{Name: "reviewer0", Instruction: "cancel this"}, sdk.SpawnRequest{Name: "reviewer1", Instruction: "finish this"})
	if err != nil {
		t.Fatal(err)
	}
	for _, child := range children {
		if err := child.Start(""); err != nil {
			t.Fatal(err)
		}
	}
	testkit.AwaitSignal(t, started[0], "cancelable child running")
	testkit.AwaitSignal(t, started[1], "surviving child running")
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
	if err := root.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if err := root.Start("summarize both"); err != nil {
		t.Fatal(err)
	}
	if result, err := root.Wait(ctx); err != nil || result.Text != "summary with one canceled review" {
		t.Fatalf("parent result after child close: %q %v", result.Text, err)
	}
	if siblingCanceled.Load() || rootCalls.Load() != 1 {
		t.Fatalf("sibling canceled=%v root calls=%d", siblingCanceled.Load(), rootCalls.Load())
	}
}
