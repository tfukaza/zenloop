package sdk_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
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
	"github.com/tfukaza/zenloop/sdk/internal/integration/testkit"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tracing"
	"github.com/tfukaza/zenloop/sdk/work"
)

// A retained cleanup failure belongs to its agent and can be queried up the
// tree. Once an agent is removed, only callers joining deletion see its error.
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
				tree := newPreparedTree(t, nil)
				ctx := tree.ctx
				tree.hooks.FailUnregister(tree.leaf.ID(), failure)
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
				case "root close":
					reports("root close", tree.root.Close(ctx), true)
				case "leaf delete":
					reports("leaf delete", tree.leaf.Delete(ctx), true)
					reports("repeated leaf delete", tree.leaf.Delete(ctx), false)
				case "branch delete":
					tree.models["root"].Then(testkit.Receiving(t, testkit.Replies("noted"), `kind="agent_cleanup"`, failure.Error()))
					reports("branch delete", tree.branch.Delete(ctx), true)
					reports("repeated branch delete", tree.branch.Delete(ctx), false)
					reports("root idle after branch deletion", tree.root.WaitIdle(ctx), false)
				case "root delete":
					reports("root delete", tree.root.Delete(ctx), true)
				}
				retained := strings.HasSuffix(ending, " close")
				reports("leaf cleanup query", tree.leaf.CleanupError(), retained)
				reports("branch cleanup query", tree.branch.CleanupError(), retained)
				reports("root cleanup query", tree.root.CleanupError(), retained)
				reports("sibling cleanup query", tree.sibling.CleanupError(), false)
				reports("root close", tree.root.Close(ctx), retained)
				reports("leaf after session close", tree.leaf.WaitClosed(ctx), retained)
				reports("branch after session close", tree.branch.WaitClosed(ctx), retained)
				reports("sibling after session close", tree.sibling.WaitClosed(ctx), false)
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

// Shutdown records canceled tools and leaves the conversation free of empty
// reports from canceled children.
func TestRootCloseRecordsCanceledWork(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tree := newRunningTree(t, testkit.BlocksUntilCanceled, testkit.BlocksUntilCanceled)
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
		requireNoChildReport(t, tree, tree.root, tree.branch.ID())
		requireNoChildReport(t, tree, tree.branch, tree.leaf.ID())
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
		tree := newRunningTree(t, testkit.BlocksUntilCanceled, testkit.BlocksUntilCanceled)
		run, err := tree.branch.StartTool("hold", json.RawMessage(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if err := tree.branch.Close(tree.ctx); err != nil {
			t.Fatal(err)
		}
		requireRecordedOnce(t, tree, tree.branch, run.ID())
		requireNoChildReport(t, tree, tree.branch, tree.leaf.ID())
		synctest.Wait()
		if err := tree.root.Close(tree.ctx); err != nil {
			t.Fatal(err)
		}
		requireRecordedOnce(t, tree, tree.branch, run.ID())
		requireNoChildReport(t, tree, tree.branch, tree.leaf.ID())
		requireNoChildReport(t, tree, tree.root, tree.branch.ID())
		tree.settle()
	})
}

func requireNoChildReport(t *testing.T, tree *lifecycleTree, parent *sdk.Session, childID string) {
	t.Helper()
	for _, text := range []string{testkit.HistoryText(parent.History()), transcriptText(t, tree.transcript(parent))} {
		if strings.Contains(text, `<background-result id="`+childID+`"`) {
			t.Errorf("unexpected report for canceled child %s", childID)
		}
	}
}

func TestDeletionLogsAndDeliversCleanupFailureOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var log bytes.Buffer
		tree := newPreparedTree(t, slog.New(slog.NewTextHandler(&log, nil)))
		failure := errors.New("branch unregister failed")
		tree.hooks.FailUnregister(tree.branch.ID(), failure)
		release := make(chan struct{})
		tree.hooks.HoldUnregister(tree.branch.ID(), release)
		tree.models["root"].Then(testkit.Receiving(t, testkit.Replies("cleanup noted"),
			`<background-result id="`+tree.branch.ID()+`" kind="agent_cleanup"`, failure.Error()))
		results := make(chan error, 2)
		for range 2 {
			go func() { results <- tree.branch.Delete(tree.ctx) }()
		}
		synctest.Wait()
		if _, ok := tree.root.Agent(tree.branch.ID()); !ok || tree.branch.Snapshot().Status != sdk.AgentDeleting {
			t.Fatal("branch removed before cleanup finished")
		}
		close(release)
		for range 2 {
			if err := <-results; testkit.Occurrences(err, failure) != 1 {
				t.Fatalf("joining deletion returned %v", err)
			}
		}
		if !strings.Contains(log.String(), "agent_id="+tree.branch.ID()) || strings.Count(log.String(), failure.Error()) != 1 {
			t.Fatalf("cleanup log = %q", log.String())
		}
		if err := tree.root.WaitIdle(tree.ctx); err != nil {
			t.Fatal(err)
		}
		if result, err := tree.root.Wait(tree.ctx); err != nil || result.Text != "cleanup noted" {
			t.Fatalf("parent result after notification: %+v, %v", result, err)
		}
		if _, ok := tree.root.Agent(tree.branch.ID()); ok || tree.branch.CleanupError() != nil || tree.root.CleanupError() != nil {
			t.Fatal("removed branch still contributes to cleanup reports")
		}
		if err := tree.branch.Delete(tree.ctx); err != nil {
			t.Fatalf("deletion replayed a historical error: %v", err)
		}
		tree.settle()
	})
}

type shutdownGateBroker struct {
	messaging.Broker
	entered, release chan struct{}
	calls            atomic.Int32
	once             sync.Once
	failure          error
}

func (b *shutdownGateBroker) Unregister(ctx context.Context, id string) error {
	b.calls.Add(1)
	b.once.Do(func() { close(b.entered) })
	<-b.release
	return errors.Join(b.Broker.Unregister(ctx, id), b.failure)
}

func TestRootTaskEndJoinsSharedCleanup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		waitCtx, cancelWait := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancelWait()
		failure := errors.New("cleanup failed")
		b := &shutdownGateBroker{Broker: testkit.LifecycleBroker(t), entered: make(chan struct{}), release: make(chan struct{}), failure: failure}
		var release sync.Once
		t.Cleanup(func() { release.Do(func() { close(b.release) }) })
		s, err := sdk.NewSession(waitCtx, &sdk.Agent{Parameters: agentctx.AgentParameters{RunEnd: agentctx.RunEndDelete, Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) {
			return testkit.Completion("retained result"), nil
		})}}, sdk.SessionConfig{WorkingDir: t.TempDir(), Messaging: b})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { release.Do(func() { close(b.release) }); _ = s.Close(context.Background()) })
		task, err := startTask(s, "finish")
		if err != nil {
			t.Fatal(err)
		}
		result, err := task.Wait(waitCtx)
		if err != nil || result.Text != "retained result" {
			t.Fatalf("result=%+v err=%v", result, err)
		}
		testkit.AwaitSignal(t, b.entered, "unregister entry")
		select {
		case <-s.Done():
			t.Fatal("shutdown skipped blocked cleanup")
		default:
		}
		if !s.Closed() {
			t.Fatal("root deletion left admission open")
		}
		results := make(chan error, 4)
		for i := range 4 {
			go func() {
				if i%2 == 0 {
					results <- s.Close(waitCtx)
				} else {
					results <- s.WaitClosed(waitCtx)
				}
			}()
		}
		synctest.Wait()
		release.Do(func() { close(b.release) })
		for range 4 {
			if err := testkit.AwaitError(t, results, "shared shutdown"); !errors.Is(err, failure) {
				t.Fatalf("cleanup error: %v", err)
			}
		}
		if b.calls.Load() != 1 {
			t.Fatalf("unregister called %d times", b.calls.Load())
		}
		if err = s.WaitClosed(waitCtx); err != nil {
			t.Fatalf("recorded deletion error retained: %v", err)
		}
		again, err := task.Wait(waitCtx)
		if err != nil || again.Text != result.Text {
			t.Fatalf("cleanup changed task result: %+v %v", again, err)
		}
	})
}

func TestSessionShutdownWaitsForCleanup(t *testing.T) {
	entered, canceled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	s := testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(ctx context.Context, _ model.Request) (model.Response, error) {
		close(entered)
		<-ctx.Done()
		close(canceled)
		<-release
		return model.Response{}, ctx.Err()
	})}})
	r, err := startTask(s, "task")
	if err != nil {
		t.Fatal(err)
	}
	testkit.AwaitSignal(t, entered, "provider entry")
	waitCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if err = s.Close(waitCtx); !errors.Is(err, context.Canceled) {
		t.Fatalf("close wait: %v", err)
	}
	testkit.AwaitSignal(t, canceled, "provider cleanup")
	select {
	case <-r.Done():
		t.Fatal("reported done before cleanup")
	default:
	}
	if _, err = startTask(s, "late"); !errors.Is(err, sdk.ErrSessionClosed) {
		t.Fatal("shutdown admission")
	}
	close(release)
	if err = s.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err = r.Wait(context.Background()); !errors.Is(err, context.Canceled) || r.Status() != work.Canceled {
		t.Fatalf("cancel result/status: %v %s", err, r.Status())
	}
	if s.History().Len() != 1 {
		t.Fatal("shutdown erased history")
	}
}

func TestConcurrentAdmissionAndInspection(t *testing.T) {
	release := make(chan struct{})
	s := testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(ctx context.Context, _ model.Request) (model.Response, error) {
		select {
		case <-release:
			return testkit.Completion("done"), nil
		case <-ctx.Done():
			return model.Response{}, ctx.Err()
		}
	})}})
	const callers = 16
	outcomes := make(chan error, callers)
	for range callers {
		go func() {
			err := s.Start("message")
			// Exercise management concurrently with admission and background execution.
			_ = s.History()
			_ = s.Snapshot()
			_ = s.Agents()
			_ = s.Closed()
			outcomes <- err
		}()
	}
	accepted := 0
	for range callers {
		err := <-outcomes
		if err == nil {
			accepted++
		} else if !errors.Is(err, sdk.ErrBusy) {
			t.Error(err)
		}
	}
	if accepted != 1 || len(sdk.RunSlotForTest(s)) != 1 {
		t.Fatalf("accepted %d overlapping tasks", accepted)
	}
	close(release)
	if _, err := s.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s.History().Len() != 2 {
		t.Fatal("rejected admissions changed history")
	}
}
