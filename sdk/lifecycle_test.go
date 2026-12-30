package sdk_test

import (
	"context"
	"errors"
	"github.com/tfukaza/zenloop/sdk/work"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tracing"
)

// Closing or deleting any node must leave every agent of the ended subtree in
// the same terminal condition, whichever path ended it, and must not disturb
// agents outside that subtree.
func TestTeardownLeavesEndedSubtreeInOneTerminalCondition(t *testing.T) {
	for _, test := range []struct {
		ending   string
		deleted  bool
		wholeSet bool
		end      func(*lifecycleTree) error
	}{
		{"root close", false, true, func(tree *lifecycleTree) error { return tree.root.Close(tree.ctx) }},
		{"branch close", false, false, func(tree *lifecycleTree) error { return tree.branch.Close(tree.ctx) }},
		{"branch delete", true, false, func(tree *lifecycleTree) error { return tree.branch.Delete(tree.ctx) }},
		{"root delete", true, true, func(tree *lifecycleTree) error { return tree.root.Delete(tree.ctx) }},
	} {
		t.Run(test.ending, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				tree := newRunningTree(t, blocksUntilCanceled, blocksUntilCanceled)
				ctx := tree.ctx
				ended := map[string]*sdk.Session{"branch": tree.branch, "leaf": tree.leaf}
				statuses := map[string]sdk.AgentStatus{"branch": sdk.AgentStopped, "leaf": sdk.AgentStopped}
				if test.wholeSet {
					ended["root"], ended["sibling"] = tree.root, tree.sibling
					statuses["root"], statuses["sibling"] = sdk.AgentIdle, sdk.AgentIdle
				} else {
					tree.expectRootNotice("canceled")
				}
				issued := make(map[string]<-chan struct{}, len(ended))
				observers := make(map[string]*sdk.Subscription, len(ended))
				for name, a := range ended {
					issued[name] = a.Done()
					var err error
					if observers[name], err = a.Observe(ctx); err != nil {
						t.Fatal(err)
					}
					t.Cleanup(observers[name].Close)
				}
				queued := "never applied"
				pending, err := tree.branch.Submit(ctx, sdk.Operation{Input: &sdk.UserMessage{Text: queued}, Urgency: messaging.Normal})
				if err != nil {
					t.Fatal(err)
				}

				if err := test.end(tree); err != nil {
					t.Fatal(err)
				}

				admission := sdk.ErrSessionClosed
				if test.deleted {
					admission = sdk.ErrAgentDeleted
				}
				if _, err := pending.Wait(ctx); !errors.Is(err, admission) {
					t.Errorf("pending operation: %v, want %v", err, admission)
				}
				for _, task := range []*sdk.Task{tree.branchTask, tree.leafTask} {
					if _, err := task.Wait(ctx); !errors.Is(err, context.Canceled) || task.Status() != work.Canceled {
						t.Errorf("task of %s: %v %s", task.AgentID(), err, task.Status())
					}
				}
				for name, a := range ended {
					if err := a.WaitClosed(ctx); err != nil {
						t.Errorf("%s: wait closed: %v", name, err)
					}
					select {
					case <-issued[name]:
					default:
						t.Errorf("%s: Done issued before the ending is still open", name)
					}
					if !doneClosed(a) || !a.Closed() || a.Inbox() != "" {
						t.Errorf("%s: done=%v closed=%v inbox=%q", name, doneClosed(a), a.Closed(), a.Inbox())
					}
					if err := a.Close(ctx); err != nil {
						t.Errorf("%s: repeated close: %v", name, err)
					}
					if _, err := a.StartInputTask(sdk.UserMessage{Text: "late"}); !errors.Is(err, admission) {
						t.Errorf("%s: late start: %v, want %v", name, err, admission)
					}
					if _, err := tree.sink.Send(ctx, a.ID(), messaging.Outgoing{Body: "late"}); err == nil {
						t.Errorf("%s: broker still accepts messages", name)
					}
					for open := true; open; {
						select {
						case _, open = <-observers[name].Changed:
						case <-ctx.Done():
							t.Fatalf("%s: observer remains open", name)
						}
					}
					if outcomes := sessionSpanOutcomes(tree.spans, a.ID()); !reflect.DeepEqual(outcomes, []string{tracing.OutcomeSuccess}) {
						t.Errorf("%s: session span ended with %q, want one success", name, outcomes)
					}
					_, indexed := tree.root.Agent(a.ID())
					_, statErr := os.Stat(tree.transcript(a))
					status, history := a.Snapshot().Status, a.History().Len()
					if test.deleted {
						if indexed || status != sdk.AgentDeleted || history != 0 || !errors.Is(statErr, os.ErrNotExist) {
							t.Errorf("%s: deleted agent retains state: indexed=%v status=%s history=%d transcript=%v", name, indexed, status, history, statErr)
						}
					} else if !indexed || status != statuses[name] || history == 0 || statErr != nil {
						t.Errorf("%s: closed agent lost state: indexed=%v status=%s (want %s) history=%d transcript=%v", name, indexed, status, statuses[name], history, statErr)
					}
				}
				if len(tree.leaf.Tasks()) != 1 || len(tree.branch.Tasks()) != 2 {
					t.Errorf("retained tasks: leaf=%d branch=%d", len(tree.leaf.Tasks()), len(tree.branch.Tasks()))
				}
				if test.deleted && test.wholeSet {
					if agents := tree.root.Agents(); len(agents) != 0 {
						t.Errorf("root deletion retains %d agents", len(agents))
					}
				}
				if test.wholeSet {
					tree.settle()
					return
				}
				for name, a := range map[string]*sdk.Session{"root": tree.root, "sibling": tree.sibling} {
					if a.Closed() || doneClosed(a) || len(sessionSpanOutcomes(tree.spans, a.ID())) != 0 {
						t.Fatalf("ending a subtree ended %s", name)
					}
				}
				// The root first reports the branch's canceled task; the sibling's next
				// result must arrive as a separate notice.
				synctest.Wait()
				tree.models["sibling"].then(replies("ok"))
				tree.expectRootNotice("sibling")
				task, err := tree.sibling.StartInputTask(sdk.UserMessage{Text: "more"})
				if err != nil {
					t.Fatal(err)
				}
				if result, err := task.Wait(ctx); err != nil || result.Text != "ok" {
					t.Fatalf("sibling after subtree ending: %+v %v", result, err)
				}
				if err := tree.root.WaitIdle(ctx); err != nil {
					t.Fatalf("root idle after subtree ending: %v", err)
				}
				tree.settle()
			})
		})
	}
}

// An ending completes only after canceled callbacks have returned, in the ended
// agent or in any descendant, and admission is closed as soon as it is requested.
func TestTeardownJoinsCanceledWorkBeforeDone(t *testing.T) {
	for _, ending := range []string{"root close", "branch close", "branch delete"} {
		for _, held := range []string{"branch", "leaf"} {
			t.Run(ending+"/"+held+" callback held", func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					release := make(chan struct{})
					unblock := sync.OnceFunc(func() { close(release) })
					defer unblock()
					branchStep, leafStep := modelStep(blocksUntilCanceled), modelStep(blocksUntilCanceled)
					if held == "branch" {
						branchStep = blocksPastCancel(release)
					} else {
						leafStep = blocksPastCancel(release)
					}
					tree := newRunningTree(t, branchStep, leafStep)
					admission := sdk.ErrSessionClosed
					result := make(chan error, 1)
					switch ending {
					case "root close":
						go func() { result <- tree.root.Close(tree.ctx) }()
					case "branch close":
						tree.expectRootNotice("canceled")
						go func() { result <- tree.branch.Close(tree.ctx) }()
					case "branch delete":
						tree.expectRootNotice("canceled")
						admission = sdk.ErrAgentDeleted
						go func() { result <- tree.branch.Delete(tree.ctx) }()
					}
					synctest.Wait()

					select {
					case err := <-result:
						t.Fatalf("ending returned while a canceled callback was running: %v", err)
					default:
					}
					waiting := map[string]*sdk.Session{"branch": tree.branch}
					if held == "leaf" {
						waiting["leaf"] = tree.leaf
					}
					if ending == "root close" {
						waiting["root"] = tree.root
					}
					for name, a := range waiting {
						if doneClosed(a) {
							t.Errorf("%s: Done closed while a canceled callback in its subtree was running", name)
						}
					}
					if ending != "root close" && (tree.root.Closed() || tree.sibling.Closed()) {
						t.Error("subtree ending closed an agent outside it")
					}
					if _, err := tree.branch.StartInputTask(sdk.UserMessage{Text: "late"}); !errors.Is(err, admission) {
						t.Errorf("start during the ending: %v, want %v", err, admission)
					}
					message := "late"
					if _, err := tree.leaf.Submit(tree.ctx, sdk.Operation{Input: &sdk.UserMessage{Text: message}}); !errors.Is(err, admission) {
						t.Errorf("descendant submit during the ending: %v, want %v", err, admission)
					}
					if _, err := tree.branch.Send(tree.ctx, tree.sink.ID(), messaging.Outgoing{Body: "late"}); !errors.Is(err, admission) {
						t.Errorf("send during the ending: %v, want %v", err, admission)
					}

					unblock()
					if err := <-result; err != nil {
						t.Fatal(err)
					}
					ended := map[string]*sdk.Session{"branch": tree.branch, "leaf": tree.leaf}
					if ending == "root close" {
						ended["root"], ended["sibling"] = tree.root, tree.sibling
					}
					for name, a := range ended {
						if !doneClosed(a) {
							t.Errorf("%s: Done open after the ending returned", name)
						}
					}
					tree.settle()
				})
			})
		}
	}
}

// Close and Delete may follow or overlap each other on one agent.
func TestCloseAndDeleteCombine(t *testing.T) {
	deletedState := func(t *testing.T, tree *lifecycleTree) {
		t.Helper()
		branch := tree.branch
		_, indexed := tree.root.Agent(branch.ID())
		if _, err := os.Stat(tree.transcript(branch)); indexed || branch.Snapshot().Status != sdk.AgentDeleted || branch.History().Len() != 0 || !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("deleted agent retains state: indexed=%v snapshot=%+v transcript=%v", indexed, branch.Snapshot(), err)
		}
		if err := branch.WaitClosed(tree.ctx); err != nil || !doneClosed(branch) || !doneClosed(tree.leaf) {
			t.Fatalf("combined ending: %v branch done=%v leaf done=%v", err, doneClosed(branch), doneClosed(tree.leaf))
		}
		for _, a := range []*sdk.Session{branch, tree.leaf} {
			if outcomes := sessionSpanOutcomes(tree.spans, a.ID()); !reflect.DeepEqual(outcomes, []string{tracing.OutcomeSuccess}) {
				t.Fatalf("session span of %s ended with %q, want one success", a.ID(), outcomes)
			}
		}
		if err := tree.root.WaitIdle(tree.ctx); err != nil || tree.root.Closed() {
			t.Fatalf("root after combined ending: %v closed=%v", err, tree.root.Closed())
		}
	}
	for _, order := range []string{"close then delete", "delete then close"} {
		t.Run(order, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				tree := newRunningTree(t, blocksUntilCanceled, blocksUntilCanceled)
				tree.expectRootNotice("canceled")
				first, second := tree.branch.Close, tree.branch.Delete
				if order == "delete then close" {
					first, second = second, first
				}
				if err := errors.Join(first(tree.ctx), second(tree.ctx)); err != nil {
					t.Fatal(err)
				}
				deletedState(t, tree)
				tree.settle()
			})
		})
	}
	for _, order := range []string{"delete during close", "close during delete"} {
		t.Run(order, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				release := make(chan struct{})
				unblock := sync.OnceFunc(func() { close(release) })
				defer unblock()
				tree := newRunningTree(t, blocksPastCancel(release), blocksUntilCanceled)
				tree.expectRootNotice("canceled")
				first, second := tree.branch.Close, tree.branch.Delete
				if order == "close during delete" {
					first, second = second, first
				}
				results := make(chan error, 2)
				go func() { results <- first(tree.ctx) }()
				synctest.Wait()
				go func() { results <- second(tree.ctx) }()
				synctest.Wait()
				select {
				case err := <-results:
					t.Fatalf("an ending returned while a canceled callback was running: %v", err)
				default:
				}
				if doneClosed(tree.branch) {
					t.Fatal("Done closed while a canceled callback was running")
				}
				unblock()
				if err := errors.Join(<-results, <-results); err != nil {
					t.Fatal(err)
				}
				deletedState(t, tree)
				tree.settle()
			})
		})
	}
	t.Run("session close then delete", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			tree := newRunningTree(t, blocksUntilCanceled, blocksUntilCanceled)
			branch := tree.branch
			if err := tree.root.Close(tree.ctx); err != nil {
				t.Fatal(err)
			}
			if err := branch.Delete(tree.ctx); !errors.Is(err, sdk.ErrSessionClosed) {
				t.Fatalf("delete after session close: %v", err)
			}
			if _, indexed := tree.root.Agent(branch.ID()); !indexed || branch.Snapshot().Status != sdk.AgentStopped || branch.History().Len() == 0 {
				t.Fatalf("closed session lost an agent to a rejected deletion: %+v", branch.Snapshot())
			}
			if _, err := os.Stat(tree.transcript(branch)); err != nil {
				t.Fatalf("transcript after rejected deletion: %v", err)
			}
			tree.settle()
		})
	})
}

// A session that fails to open leaves no transcript file behind.
func TestFailedSessionOpenLeavesNoTranscript(t *testing.T) {
	unavailable := errors.New("broker unavailable")
	refusing := &inboxHooks{}
	refusing.onRegister(func(context.Context, string) error { return unavailable })
	transcripts := t.TempDir()
	_, err := sdk.NewSession(t.Context(), &sdk.Agent{Parameters: agentctx.AgentParameters{Model: newScriptedModel(t, "root")}},
		sdk.SessionConfig{WorkingDir: t.TempDir(), TranscriptDir: transcripts, Messaging: hookedBroker{Broker: lifecycleBroker(t), hooks: refusing}})
	if !errors.Is(err, unavailable) {
		t.Fatalf("open with a failing broker: %v", err)
	}
	var files []string
	if err := filepath.WalkDir(transcripts, func(path string, entry os.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			files = append(files, path)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(files) != 0 {
		t.Fatalf("failed open left transcript files: %v", files)
	}
}

// A Spawn that is still preparing children when its agent ends, or whose
// preparation fails, reports the lifecycle reason and leaves nothing behind:
// no agent in the roster, no broker registration, no transcript, no open span.
func TestSpawnThatLosesToAnEnding(t *testing.T) {
	discarded := func(t *testing.T, tree *lifecycleTree, ids ...string) {
		t.Helper()
		if err := tree.root.Close(tree.ctx); err != nil {
			t.Fatal(err)
		}
		if leaked := tree.hooks.leaked(); len(leaked) != 0 {
			t.Errorf("registrations never released: %v", leaked)
		}
		for _, id := range ids {
			if _, indexed := tree.root.Agent(id); indexed {
				t.Errorf("discarded child %s is in the roster", id)
			}
			if _, err := os.Stat(filepath.Join(tree.transcripts, tree.root.ID(), id+".jsonl")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("discarded child %s left a transcript: %v", id, err)
			}
			if outcomes := sessionSpanOutcomes(tree.spans, id); !reflect.DeepEqual(outcomes, []string{tracing.OutcomeError}) {
				t.Errorf("discarded child %s: session span ended with %q, want one error", id, outcomes)
			}
		}
	}
	for _, ending := range []struct {
		name string
		want error
	}{
		{"root close", sdk.ErrSessionClosed},
		{"root delete", sdk.ErrSessionClosed},
		{"child close", sdk.ErrSessionClosed},
		{"child delete", sdk.ErrAgentDeleted},
	} {
		for _, registration := range []string{"honors cancellation", "ignores cancellation"} {
			t.Run(ending.name+"/registration "+registration, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					release := make(chan struct{})
					unblock := sync.OnceFunc(func() { close(release) })
					defer unblock()
					tree := newPreparedTree(t)
					parent, name := tree.root, "sibling"
					if strings.HasPrefix(ending.name, "child") {
						parent, name = tree.branch, "leaf"
					}
					var held string
					tree.hooks.detachRegister = registration == "ignores cancellation"
					tree.hooks.onRegister(func(ctx context.Context, id string) error {
						held = id
						if registration == "honors cancellation" {
							select {
							case <-release:
							case <-ctx.Done():
								return ctx.Err()
							}
							return nil
						}
						<-release
						return nil
					})
					spawned, ended := make(chan error, 1), make(chan error, 1)
					go func() {
						_, err := parent.Spawn(sdk.SpawnRequest{Name: name, Instruction: "work"})
						spawned <- err
					}()
					synctest.Wait()
					go func() {
						if strings.HasSuffix(ending.name, "delete") {
							ended <- parent.Delete(tree.ctx)
						} else {
							ended <- parent.Close(tree.ctx)
						}
					}()
					synctest.Wait()
					unblock()
					if err := <-spawned; !errors.Is(err, ending.want) {
						t.Errorf("spawn that lost to %s: %v, want %v", ending.name, err, ending.want)
					}
					if err := <-ended; err != nil {
						t.Fatal(err)
					}
					tree.hooks.onRegister(nil)
					discarded(t, tree, held)
					tree.settle()
				})
			})
		}
	}
	t.Run("second child fails to register", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			unavailable := errors.New("broker refused the registration")
			tree := openLifecycleTree(t)
			var requested []string
			tree.hooks.onRegister(func(_ context.Context, id string) error {
				requested = append(requested, id)
				if len(requested) == 2 {
					return unavailable
				}
				return nil
			})
			children, err := tree.root.Spawn(sdk.SpawnRequest{Name: "branch", Instruction: "work"}, sdk.SpawnRequest{Name: "sibling", Instruction: "work"})
			if !errors.Is(err, unavailable) || len(children) != 0 || len(requested) != 2 {
				t.Fatalf("batch with a failing registration: %d children, %d registrations, %v", len(children), len(requested), err)
			}
			if agents := tree.root.Agents(); len(agents) != 1 {
				t.Fatalf("failed batch published children: %+v", agents)
			}
			tree.hooks.onRegister(nil)
			discarded(t, tree, requested...)
			tree.settle()
		})
	})
}

type traceEndProbe struct {
	tracing.ProcessorBase
	onTraceEnd func()
}

func (p *traceEndProbe) OnTraceEnd(context.Context, tracing.TraceSnapshot) { p.onTraceEnd() }

// The session's Done closes after the shared cleanup, of which ending the trace
// is the last observable step.
func TestSessionDoneClosesAfterSharedCleanup(t *testing.T) {
	var root *sdk.Session
	var openAtTraceEnd atomic.Bool
	provider, err := tracing.NewProvider(tracing.Config{Processors: []tracing.Processor{&traceEndProbe{onTraceEnd: func() {
		openAtTraceEnd.Store(!doneClosed(root))
	}}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })
	root, err = sdk.NewSession(t.Context(), &sdk.Agent{Parameters: agentctx.AgentParameters{Model: newScriptedModel(t, "root")}}, sdk.SessionConfig{WorkingDir: t.TempDir(), Tracing: provider})
	if err != nil {
		t.Fatal(err)
	}
	if err := root.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !openAtTraceEnd.Load() || !doneClosed(root) {
		t.Fatalf("Done open at trace end = %v, closed after Close = %v", openAtTraceEnd.Load(), doneClosed(root))
	}
}

// When the backend context ends while a task runs, work queued behind that
// task is rejected because the session closed. The model ends the backend and
// returns in one step, so the task usually reaches its end before the close
// has rejected the queue; both orders must give the same answer.
func TestBackendCancellationRejectsQueuedWorkAsClosed(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	backend, endBackend := context.WithCancel(ctx)
	defer endBackend()
	entered, queuedBehind := make(chan struct{}), make(chan struct{})
	scripted := newScriptedModel(t, "root", func(c context.Context, _ model.Request) (model.Response, error) {
		close(entered)
		select {
		case <-queuedBehind:
		case <-c.Done():
		}
		endBackend()
		return model.Response{}, context.Canceled
	})
	root, err := sdk.NewSession(backend, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: scripted}}, sdk.SessionConfig{WorkingDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close(context.Background()) })
	if _, err := root.StartInputTask(sdk.UserMessage{Text: "go"}); err != nil {
		t.Fatal(err)
	}
	awaitSignal(t, entered, "model call")
	queued := "queued behind the task"
	handle, err := root.Submit(ctx, sdk.Operation{Input: &sdk.UserMessage{Text: queued}, Urgency: messaging.Normal})
	if err != nil {
		t.Fatal(err)
	}
	close(queuedBehind)
	if task, err := handle.Wait(ctx); task != nil || !errors.Is(err, sdk.ErrSessionClosed) {
		t.Fatalf("queued work after the backend ended: task=%v err=%v", task != nil, err)
	}
	if err := root.WaitClosed(ctx); err != nil {
		t.Fatal(err)
	}
}
