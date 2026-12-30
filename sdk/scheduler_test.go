package sdk_test

import (
	"context"
	"encoding/json"
	"errors"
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
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
)

// A prepared child has not started, so nothing may run it: work that arrives
// early waits, untouched, for the task its parent's Start gives it.
func TestPreparedChildWorkWaitsForItsFirstTask(t *testing.T) {
	for _, arrival := range []string{"broker message", "background result"} {
		t.Run(arrival, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newStateHarness(t, "prepared child", true)
				child := h.prepare(h.root, "worker")
				var waiting string
				switch arrival {
				case "broker message":
					waiting = "note from a peer"
					h.send(child, waiting)
				case "background result":
					run, err := child.StartTool("hold", json.RawMessage(`{}`))
					if err != nil {
						t.Fatal(err)
					}
					run.Cancel()
					if _, err := run.Wait(h.ctx); !errors.Is(err, context.Canceled) {
						t.Fatalf("canceled tool: %v", err)
					}
					waiting = `<background-result id="` + run.ID() + `"`
				}
				synctest.Wait()
				if tasks, history, calls := len(child.Tasks()), child.History().Len(), h.models["worker"].count(); tasks != 0 || history != 0 || calls != 0 {
					t.Fatalf("unstarted child ran: tasks=%d history=%d model calls=%d", tasks, history, calls)
				}
				if unread := h.unread(child); arrival == "broker message" && !reflect.DeepEqual(unread, []string{waiting}) {
					t.Fatalf("unread messages before the first task: %q", unread)
				}
				expired, cancel := context.WithCancel(t.Context())
				cancel()
				if err := errors.Join(h.root.WaitIdle(expired), child.WaitIdle(expired)); err != nil {
					t.Fatalf("idle wait blocks on work no task can take yet: %v", err)
				}

				h.models["worker"].then(receiving(t, replies("reviewed"), "wait", waiting))
				h.models["root"].then(receiving(t, replies("done"), "reviewed"))
				if result, err := h.start(h.root, "go").Wait(h.ctx); err != nil || result.Text != "done" {
					t.Fatalf("parent task: %+v %v", result, err)
				}
				synctest.Wait()
				if tasks, unread := len(child.Tasks()), h.unread(child); tasks != 1 || len(unread) != 0 {
					t.Fatalf("after the first task: tasks=%d unread=%q", tasks, unread)
				}
				for _, scripted := range h.models {
					scripted.settled()
				}
			})
		})
	}
}

// A stopped or failed agent is not woken by its inbox: the message stays
// unread, history and tasks stay as they were, and an idle wait does not block.
func TestHaltedAgentsLeaveMessagesUnread(t *testing.T) {
	for _, state := range []string{"stopped", "failed"} {
		t.Run(state, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				expired, cancel := context.WithCancel(t.Context())
				cancel()
				inAgentState(t, state, true, func(h *stateHarness, a *sdk.Session) {
					history, tasks := a.History(), len(a.Tasks())
					h.send(a, "arrives while halted")
					synctest.Wait()
					if after := a.History(); !reflect.DeepEqual(after, history) || len(a.Tasks()) != tasks {
						t.Fatalf("halted agent consumed its inbox: history %d → %d, tasks %d → %d", history.Len(), after.Len(), tasks, len(a.Tasks()))
					}
					if unread := h.unread(a); !reflect.DeepEqual(unread, []string{"arrives while halted"}) {
						t.Fatalf("unread messages: %q", unread)
					}
					if err := a.WaitIdle(expired); err != nil {
						t.Fatalf("idle wait with an unread message: %v", err)
					}
					if state != "stopped" {
						return
					}
					h.modelOf(a).then(receiving(t, replies("resumed"), "arrives while halted"))
					if result, err := h.start(a, "resume").Wait(h.ctx); err != nil || result.Text != "resumed" {
						t.Fatalf("explicit start after a stop: %+v %v", result, err)
					}
					if unread := h.unread(a); len(unread) != 0 {
						t.Fatalf("resumed task left messages unread: %q", unread)
					}
				})
			})
		})
	}
}

// Background work that ends after its agent stopped or failed is still recorded
// in that agent's history, without starting a task.
func TestHaltedAgentsRecordLateBackgroundResults(t *testing.T) {
	for _, test := range []struct {
		state  string
		status sdk.AgentStatus
	}{{"stopped", sdk.AgentStopped}, {"failed", sdk.AgentFailed}} {
		t.Run(test.state, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				expired, cancel := context.WithCancel(t.Context())
				cancel()
				inAgentState(t, test.state, false, func(h *stateHarness, a *sdk.Session) {
					run, err := a.StartTool("hold", json.RawMessage(`{}`))
					if err != nil {
						t.Fatal(err)
					}
					synctest.Wait()
					recorded, tasks := a.History().Len(), len(a.Tasks())
					run.Cancel()
					if _, err := run.Wait(h.ctx); !errors.Is(err, context.Canceled) {
						t.Fatalf("canceled tool: %v", err)
					}
					synctest.Wait()
					history := a.History()
					if history.Len() != recorded+1 || len(a.Tasks()) != tasks || a.Snapshot().Status != test.status {
						t.Fatalf("late result: history %d → %d, tasks %d → %d, status %s", recorded, history.Len(), tasks, len(a.Tasks()), a.Snapshot().Status)
					}
					last := history.At(history.Len() - 1)
					if last.Role() != model.User || !strings.Contains(last.Text(), `<background-result id="`+run.ID()+`"`) || !strings.Contains(last.Text(), "<status>canceled</status>") {
						t.Fatalf("recorded result: %s %q", last.Role(), last.Text())
					}
					if err := a.WaitIdle(expired); err != nil {
						t.Fatalf("idle wait after the result was recorded: %v", err)
					}
				})
			})
		})
	}
}

// While an edit has left the conversation invalid, the scheduler neither
// delivers an unread message nor starts a task for it.
func TestInvalidHistoryHoldsUnreadMessages(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := invalidConversation(t)
		root := h.root
		history, tasks := root.History(), len(root.Tasks())
		h.send(root, "arrives while invalid")
		synctest.Wait()
		if after := root.History(); !reflect.DeepEqual(after, history) || len(root.Tasks()) != tasks {
			t.Fatalf("invalid conversation changed: history %d → %d, tasks %d → %d", history.Len(), after.Len(), tasks, len(root.Tasks()))
		}
		if unread := h.unread(root); !reflect.DeepEqual(unread, []string{"arrives while invalid"}) {
			t.Fatalf("unread messages: %q", unread)
		}
		expired, cancel := context.WithCancel(t.Context())
		cancel()
		if err := root.WaitIdle(expired); err != nil {
			t.Fatalf("idle wait blocks on a message the conversation cannot take: %v", err)
		}
		for _, scripted := range h.models {
			scripted.settled()
		}
	})
}

// A started child that cannot get a subagent slot is still owed its unread
// message: the scheduler leaves the message in the inbox and an idle wait keeps
// waiting for it.
func TestUnreadMessageWaitsForCapacity(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		expired, cancel := context.WithCancel(t.Context())
		cancel()
		inAgentState(t, "child at capacity", true, func(h *stateHarness, a *sdk.Session) {
			history, tasks := a.History(), len(a.Tasks())
			h.send(a, "waits for capacity")
			synctest.Wait()
			if after := a.History(); !reflect.DeepEqual(after, history) || len(a.Tasks()) != tasks {
				t.Fatalf("child without capacity consumed its inbox: history %d → %d, tasks %d → %d", history.Len(), after.Len(), tasks, len(a.Tasks()))
			}
			if unread := h.unread(a); !reflect.DeepEqual(unread, []string{"waits for capacity"}) {
				t.Fatalf("unread messages: %q", unread)
			}
			if err := a.WaitIdle(expired); !errors.Is(err, context.Canceled) {
				t.Fatalf("idle wait with a message waiting for capacity: %v", err)
			}
		})
	})
}

// The root is not counted against the subagent limit: with every slot taken it
// still starts a task for queued input.
func TestRootTaskStartsWhenSubagentSlotsAreTaken(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		inAgentState(t, "child at capacity", false, func(h *stateHarness, _ *sdk.Session) {
			h.models["root"].then(receiving(t, replies("root follow-up"), "for the root"))
			message := "for the root"
			handle, err := h.root.Submit(h.ctx, sdk.Operation{Input: &sdk.UserMessage{Text: message}})
			if err != nil {
				t.Fatal(err)
			}
			task, err := handle.Wait(h.ctx)
			if err != nil || task == nil {
				t.Fatalf("root input with no subagent slot free: task=%v err=%v", task != nil, err)
			}
			if result, err := task.Wait(h.ctx); err != nil || result.Text != "root follow-up" {
				t.Fatalf("root task: %+v %v", result, err)
			}
		})
	})
}

// A configuration update is applied to an agent that may not run, and applying
// it must not hand that agent the other work that is waiting for it.
func TestIdleUpdateDoesNotTakeOtherWaitingWork(t *testing.T) {
	applied := func(t *testing.T, h *stateHarness, a *sdk.Session) {
		t.Helper()
		prompt := "updated while other work waits"
		handle, err := a.Update(h.ctx, sdk.AgentUpdate{Parameters: sdk.AgentParametersUpdate{SystemPrompt: &prompt}})
		if err != nil {
			t.Fatal(err)
		}
		if task, err := handle.Wait(h.ctx); task != nil || err != nil || a.Parameters().SystemPrompt != prompt {
			t.Fatalf("idle update: task=%v err=%v prompt=%q", task != nil, err, a.Parameters().SystemPrompt)
		}
		synctest.Wait()
	}
	untouched := func(t *testing.T, h *stateHarness, a *sdk.Session, history model.List[model.Message], tasks int, unread ...string) {
		t.Helper()
		if after := a.History(); !reflect.DeepEqual(after, history) || len(a.Tasks()) != tasks {
			t.Errorf("update took waiting work: history %d → %d, tasks %d → %d", history.Len(), after.Len(), tasks, len(a.Tasks()))
		}
		if got := h.unread(a); len(unread) > 0 && !reflect.DeepEqual(got, unread) {
			t.Errorf("unread messages after the update: %q", got)
		}
	}
	t.Run("prepared child with an unread message", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := newStateHarness(t, "prepared child", true)
			child := h.prepare(h.root, "worker")
			h.send(child, "waits for the first task")
			synctest.Wait()
			applied(t, h, child)
			untouched(t, h, child, child.History(), 0, "waits for the first task")
			if history := child.History().Len(); history != 0 {
				t.Errorf("prepared child's history has %d messages", history)
			}
		})
	})
	t.Run("prepared child with a background result", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := newStateHarness(t, "prepared child", true)
			child := h.prepare(h.root, "worker")
			run, err := child.StartTool("hold", json.RawMessage(`{}`))
			if err != nil {
				t.Fatal(err)
			}
			run.Cancel()
			_, _ = run.Wait(h.ctx)
			synctest.Wait()
			applied(t, h, child)
			if history, tasks := child.History().Len(), len(child.Tasks()); history != 0 || tasks != 0 {
				t.Errorf("update recorded a result for a child that has not started: history=%d tasks=%d", history, tasks)
			}
		})
	})
	t.Run("stopped agent with an unread message", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			inAgentState(t, "stopped", true, func(h *stateHarness, a *sdk.Session) {
				history, tasks := a.History(), len(a.Tasks())
				h.send(a, "waits for a start")
				synctest.Wait()
				applied(t, h, a)
				untouched(t, h, a, history, tasks, "waits for a start")
			})
		})
	})
	t.Run("invalid history with an unread message", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := invalidConversation(t)
			history, tasks := h.root.History(), len(h.root.Tasks())
			h.send(h.root, "waits for a repair")
			synctest.Wait()
			applied(t, h, h.root)
			untouched(t, h, h.root, history, tasks, "waits for a repair")
			for _, scripted := range h.models {
				scripted.settled()
			}
		})
	})
}

// invalidConversation returns a harness whose root finished one task and whose
// history an edit then left with a tool call that has no result.
func invalidConversation(t *testing.T) *stateHarness {
	t.Helper()
	h := newStateHarness(t, "invalid history", true)
	h.models["root"].then(callsTool("noop", struct{}{}), replies("done"))
	if result, err := h.start(h.root, "go").Wait(h.ctx); err != nil || result.Text != "done" {
		t.Fatalf("first task: %+v %v", result, err)
	}
	var editErr *sdk.ContextEditError
	err := h.root.EditContext(h.ctx, func(c sdk.ContextEditContext) error {
		ids, err := c.Editor.IDs()
		if err != nil {
			return err
		}
		for _, id := range ids {
			entry, err := c.Editor.Get(id)
			if err != nil {
				return err
			}
			if entry.Message.Role() == model.Tool {
				return c.Editor.Remove(id)
			}
		}
		return errors.New("no tool result to remove")
	})
	if !errors.As(err, &editErr) {
		t.Fatalf("edit that orphans a tool call: %v", err)
	}
	return h
}

// A background result that ends while the conversation is invalid is not
// recorded, and an idle wait does not block on it.
func TestInvalidHistoryHoldsBackgroundResults(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := invalidConversation(t)
		root := h.root
		run, err := root.StartTool("hold", json.RawMessage(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		history, tasks := root.History(), len(root.Tasks())
		run.Cancel()
		if _, err := run.Wait(h.ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled tool: %v", err)
		}
		synctest.Wait()
		if after := root.History(); !reflect.DeepEqual(after, history) || len(root.Tasks()) != tasks {
			t.Fatalf("invalid conversation changed: history %d → %d, tasks %d → %d", history.Len(), after.Len(), tasks, len(root.Tasks()))
		}
		expired, cancel := context.WithCancel(t.Context())
		cancel()
		if err := root.WaitIdle(expired); err != nil {
			t.Fatalf("idle wait blocks on a result the conversation cannot take: %v", err)
		}
		for _, scripted := range h.models {
			scripted.settled()
		}
	})
}

// When a background result cannot be recorded, the agent fails and the runtime
// stops trying: idle and result waits return, and nothing keeps appending to
// the transcript. Session close retries the recording once and reports it.
func TestUnrecordableResultSettles(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var failing atomic.Bool
	journalFull := errors.New("journal full")
	transcripts := t.TempDir()
	scripted := newScriptedModel(t, "root", replies("done"))
	root, err := sdk.NewSession(t.Context(), &sdk.Agent{Parameters: agentctx.AgentParameters{Model: scripted}, Tools: []tool.Tool{heldTool(t)}}, sdk.SessionConfig{
		WorkingDir:    t.TempDir(),
		TranscriptDir: transcripts,
		Checkpoint: func(sdk.Checkpoint) error {
			if failing.Load() {
				return journalFull
			}
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close(context.Background()) })
	task, err := root.StartInputTask(sdk.UserMessage{Text: "go"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := task.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	run, err := root.StartTool("hold", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	// Input queued while an edit holds the agent is still waiting when the
	// recording fails.
	editing, release, edited := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		edited <- root.EditContext(ctx, func(c sdk.ContextEditContext) error {
			close(editing)
			select {
			case <-release:
			case <-c.Done():
			}
			return nil
		})
	}()
	awaitSignal(t, editing, "held edit")
	queued := "queued behind the edit"
	stranded, err := root.Submit(ctx, sdk.Operation{Input: &sdk.UserMessage{Text: queued}})
	if err != nil {
		t.Fatal(err)
	}
	failing.Store(true)
	run.Cancel()
	_, _ = run.Wait(ctx)
	close(release)
	if err := awaitError(t, edited, "held edit"); err != nil {
		t.Fatal(err)
	}

	// Two seconds is far more than a settled runtime needs; a runtime that keeps
	// retrying the recording never becomes idle.
	settled, stop := context.WithTimeout(ctx, 2*time.Second)
	defer stop()
	if err := root.WaitIdle(settled); err != nil {
		t.Fatalf("idle wait with an unrecordable result: %v", err)
	}
	if result, err := root.Wait(settled); err != nil || result.Text != "done" {
		t.Fatalf("result wait with an unrecordable result: %+v %v", result, err)
	}
	if status := root.Snapshot().Status; status != sdk.AgentFailed {
		t.Fatalf("status after a failed recording: %s", status)
	}
	if task, err := stranded.Wait(settled); task != nil || !errors.Is(err, sdk.ErrAgentFailed) {
		t.Fatalf("input queued on the agent that failed: task=%v err=%v", task != nil, err)
	}
	if err := root.Close(ctx); !errors.Is(err, journalFull) {
		t.Fatalf("close after a failed recording: %v", err)
	}
	attempts := strings.Count(transcriptText(t, filepath.Join(transcripts, root.ID(), root.ID()+".jsonl")), `<background-result id="`+run.ID()+`"`)
	if attempts < 1 || attempts > 2 {
		t.Fatalf("transcript holds %d recording attempts, want the failed one and at most the retry at close", attempts)
	}
	scripted.settled()
}

// An idle wait that started while an agent was ending returns when that ending
// finishes, and until then it keeps waiting: for a child's close or deletion
// and for the session's own close.
func TestIdleWaitFollowsAnEndingToItsFinish(t *testing.T) {
	for _, ending := range []string{"child close", "child delete", "root close"} {
		t.Run(ending, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				release := make(chan struct{})
				unblock := sync.OnceFunc(func() { close(release) })
				defer unblock()
				tree := newPreparedTree(t)
				tree.hooks.holdUnregister(tree.branch.ID(), release)
				ended := make(chan error, 1)
				go func() {
					switch ending {
					case "child close":
						ended <- tree.branch.Close(tree.ctx)
					case "child delete":
						ended <- tree.branch.Delete(tree.ctx)
					case "root close":
						ended <- tree.root.Close(tree.ctx)
					}
				}()
				synctest.Wait()
				idle := make(chan error, 1)
				go func() { idle <- tree.root.WaitIdle(tree.ctx) }()
				synctest.Wait()
				select {
				case err := <-idle:
					t.Fatalf("idle wait returned while the ending was still cleaning up: %v", err)
				default:
				}
				unblock()
				if err := <-idle; err != nil {
					t.Fatalf("idle wait after the ending finished: %v", err)
				}
				if err := <-ended; err != nil {
					t.Fatal(err)
				}
				tree.settle()
			})
		})
	}
}

// A wake that the session's close interrupts is not an error for idle and
// result waits: they wait for the close and then report what was retained.
func TestInterruptedWakeIsNotReportedDuringClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		var mu sync.Mutex
		saved := make(map[string][]sdk.CheckpointMessage)
		readStarted, releaseRead, releaseCleanup := make(chan struct{}), make(chan struct{}), make(chan struct{})
		finishRead := sync.OnceFunc(func() { close(releaseRead) })
		finishCleanup := sync.OnceFunc(func() { close(releaseCleanup) })
		defer finishCleanup()
		defer finishRead()
		hooks := new(inboxHooks)
		scripted := newScriptedModel(t, "root", replies("retained result"))
		root, err := sdk.NewSession(ctx, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: scripted}}, sdk.SessionConfig{
			WorkingDir: t.TempDir(),
			Messaging:  hookedBroker{Broker: lifecycleBroker(t), hooks: hooks},
			Checkpoint: func(c sdk.Checkpoint) error {
				mu.Lock()
				defer mu.Unlock()
				if c.Context != nil {
					saved[c.Context.AgentID] = append(saved[c.Context.AgentID], c.Context.Messages...)
				}
				return nil
			},
			Hibernation: sdk.HibernationConfig{IdleTimeout: time.Hour, ReadContext: func(c context.Context, _, agentID string) ([]sdk.CheckpointMessage, error) {
				close(readStarted)
				<-releaseRead
				if err := c.Err(); err != nil {
					return nil, err
				}
				mu.Lock()
				defer mu.Unlock()
				return append([]sdk.CheckpointMessage(nil), saved[agentID]...), nil
			}},
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = root.Close(context.Background()) })
		task, err := root.StartInputTask(sdk.UserMessage{Text: "go"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := task.Wait(ctx); err != nil {
			t.Fatal(err)
		}
		time.Sleep(3 * time.Hour)
		if !root.Snapshot().Hibernated {
			t.Fatal("idle root stayed loaded")
		}
		hooks.holdUnregister(root.ID(), releaseCleanup)
		edited := make(chan error, 1)
		go func() { edited <- root.EditContext(ctx, func(sdk.ContextEditContext) error { return nil }) }()
		<-readStarted
		root.Cancel()
		finishRead()
		if err := <-edited; !errors.Is(err, sdk.ErrSessionClosed) {
			t.Fatalf("edit whose wake the close interrupted: %v", err)
		}
		synctest.Wait()

		idle, result := make(chan error, 1), make(chan error, 1)
		var retained sdk.TaskResult
		go func() { idle <- root.WaitIdle(ctx) }()
		go func() {
			var err error
			retained, err = root.Wait(ctx)
			result <- err
		}()
		synctest.Wait()
		select {
		case err := <-idle:
			t.Fatalf("idle wait during the close: %v", err)
		case err := <-result:
			t.Fatalf("result wait during the close: %v", err)
		default:
		}
		finishCleanup()
		if err := errors.Join(<-idle, <-result); err != nil || retained.Text != "retained result" {
			t.Fatalf("waits after the close: %v, result %q", err, retained.Text)
		}
		if residency := root.Snapshot().ResidencyError; residency != "" {
			t.Fatalf("ended agent kept a residency error: %s", residency)
		}
	})
}
