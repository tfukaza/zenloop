package sdk_test

import (
	"context"
	"encoding/json"
	"errors"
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
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"
)

var (
	errProviderFailed = errors.New("provider failed")
	errAfterSave      = errors.New("broker failed after the save")
)

// stateHarness owns one session whose recipes are root → {worker → leaf, occupier}.
// Every model is scripted, so a task or turn the scenario did not plan fails the test.
type stateHarness struct {
	t      *testing.T
	ctx    context.Context
	state  string
	hooks  *inboxHooks
	root   *sdk.Session
	sink   messaging.Agent
	models map[string]*scriptedModel
	recipe map[string]string

	// holdAfterDelivery blocks the root's next AfterDelivery callback.
	holdAfterDelivery atomic.Pointer[chan struct{}]
}

func (h *stateHarness) modelOf(a *sdk.Session) *scriptedModel { return h.models[h.recipe[a.ID()]] }

// spawnName names a subagent recipe the agent declares.
func (h *stateHarness) spawnName(a *sdk.Session) string {
	if a == h.root {
		return "worker"
	}
	return "leaf"
}

func (h *stateHarness) prepare(parent *sdk.Session, name string) *sdk.Session {
	h.t.Helper()
	children, err := parent.Spawn(sdk.SpawnRequest{Name: name, Instruction: "wait"})
	if err != nil {
		h.t.Fatal(err)
	}
	h.recipe[children[0].ID()] = name
	return children[0]
}

func (h *stateHarness) start(a *sdk.Session, text string) *sdk.Task {
	h.t.Helper()
	task, err := a.StartInputTask(sdk.UserMessage{Text: text})
	if err != nil {
		h.t.Fatal(err)
	}
	return task
}

func (h *stateHarness) send(to *sdk.Session, body string) {
	h.t.Helper()
	if _, err := h.sink.Send(h.ctx, to.ID(), messaging.Outgoing{Body: body}); err != nil {
		h.t.Fatal(err)
	}
}

func (h *stateHarness) unread(a *sdk.Session) []string {
	h.t.Helper()
	messages, err := a.PeekMessages(h.ctx, messaging.ReadOptions{MaxMessages: 8, MaxBytes: 4096})
	if err != nil {
		h.t.Fatal(err)
	}
	bodies := make([]string, len(messages))
	for i, message := range messages {
		bodies[i] = message.Body
	}
	return bodies
}

func newStateHarness(t *testing.T, state string, idleWakeup bool) *stateHarness {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)
	h := &stateHarness{t: t, ctx: ctx, state: state, hooks: new(inboxHooks), models: make(map[string]*scriptedModel), recipe: make(map[string]string)}
	for _, name := range []string{"root", "worker", "occupier", "leaf"} {
		h.models[name] = newScriptedModel(t, name)
	}
	base := lifecycleBroker(t)
	var err error
	if h.sink, err = base.Register(ctx, "sink"); err != nil {
		t.Fatal(err)
	}
	held := heldTool(t)
	noop := tooltest.Fixture{Spec: spec("noop"), Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`{"text":"ok"}`), nil
	}}
	leaf := &sdk.Agent{Name: "leaf", Description: "leaf", Parameters: agentctx.AgentParameters{Model: h.models["leaf"]}}
	worker := &sdk.Agent{Name: "worker", Description: "worker", Parameters: agentctx.AgentParameters{Model: h.models["worker"]}, Tools: []tool.Tool{held}, Subagents: []*sdk.Agent{leaf}}
	occupier := &sdk.Agent{Name: "occupier", Description: "occupier", Parameters: agentctx.AgentParameters{Model: h.models["occupier"]}}
	h.root, err = sdk.NewSession(t.Context(), &sdk.Agent{
		Parameters: agentctx.AgentParameters{Model: h.models["root"]},
		Tools:      []tool.Tool{held, noop},
		Subagents:  []*sdk.Agent{worker, occupier},
		Callbacks: sdk.AgentCallbacks{AfterDelivery: []sdk.AfterDeliveryCallback{func(c sdk.DeliveryResultContext) {
			if release := h.holdAfterDelivery.Swap(nil); release != nil {
				select {
				case <-*release:
				case <-c.Done():
				}
			}
		}}},
	}, sdk.SessionConfig{WorkingDir: t.TempDir(), Messaging: hookedBroker{Broker: base, hooks: h.hooks}, Delivery: sdk.DeliveryConfig{DisableIdleWakeup: !idleWakeup}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.root.Close(context.Background()) })
	h.recipe[h.root.ID()] = "root"
	return h
}

// inAgentState puts one agent into the named lifecycle state and calls probe
// from the test goroutine while that state holds. States naming a child probe
// a worker; the others probe the root. It must run inside a synctest bubble:
// after the state ends it waits for the runtime to settle and requires every
// model to have made exactly its scripted calls.
func inAgentState(t *testing.T, state string, idleWakeup bool, probe func(h *stateHarness, a *sdk.Session)) {
	t.Helper()
	h := newStateHarness(t, state, idleWakeup)
	ctx, root := h.ctx, h.root
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	canceledTask := func(task *sdk.Task) {
		t.Helper()
		if _, err := task.Wait(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled task: %v", err)
		}
	}
	switch state {
	case "idle":
		probe(h, root)
	case "stopped":
		h.models["root"].then(blocksUntilCanceled)
		task := h.start(root, "first")
		synctest.Wait()
		task.Cancel()
		canceledTask(task)
		probe(h, root)
	case "failed":
		h.models["root"].then(failsWith(errProviderFailed))
		if _, err := h.start(root, "first").Wait(ctx); !errors.Is(err, errProviderFailed) {
			t.Fatalf("failing task: %v", err)
		}
		probe(h, root)
	case "busy":
		h.models["root"].then(blocksUntilCanceled)
		h.start(root, "first")
		synctest.Wait()
		probe(h, root)
	case "canceling":
		h.models["root"].then(blocksPastCancel(release))
		task := h.start(root, "first")
		synctest.Wait()
		task.Cancel()
		synctest.Wait()
		probe(h, root)
		unblock()
		canceledTask(task)
	case "editing":
		edited := make(chan error, 1)
		go func() {
			edited <- root.EditContext(ctx, func(c sdk.ContextEditContext) error {
				select {
				case <-release:
				case <-c.Done():
				}
				return nil
			})
		}()
		synctest.Wait()
		probe(h, root)
		unblock()
		if err := <-edited; err != nil {
			t.Fatalf("held edit: %v", err)
		}
	case "delivering":
		h.hooks.holdNextConsume(root.ID(), release)
		delivered := make(chan error, 1)
		go func() {
			_, err := root.DeliverPending(ctx)
			delivered <- err
		}()
		synctest.Wait()
		probe(h, root)
		unblock()
		if err := <-delivered; err != nil {
			t.Fatalf("held delivery: %v", err)
		}
	case "failed while reserved":
		h.hooks.failAfterSave(root.ID(), errAfterSave)
		h.holdAfterDelivery.Store(&release)
		h.send(root, "saved before the failure")
		delivered := make(chan error, 1)
		go func() {
			_, err := root.DeliverPending(ctx)
			delivered <- err
		}()
		synctest.Wait()
		probe(h, root)
		unblock()
		if err := <-delivered; !errors.Is(err, errAfterSave) {
			t.Fatalf("delivery with a failing broker: %v", err)
		}
	case "failing task", "failed and stopped":
		h.hooks.failAfterSave(root.ID(), errAfterSave)
		h.holdAfterDelivery.Store(&release)
		h.send(root, "saved before the failure")
		task := h.start(root, "first")
		synctest.Wait()
		if state == "failing task" {
			probe(h, root)
		} else {
			task.Cancel()
		}
		unblock()
		if _, err := task.Wait(ctx); err == nil {
			t.Fatal("task survived a broker failure after the save")
		}
		if state == "failed and stopped" {
			probe(h, root)
		}
	case "closed":
		if err := root.Close(ctx); err != nil {
			t.Fatal(err)
		}
		probe(h, root)
	case "deleted":
		if err := errors.Join(root.Delete(ctx), root.WaitClosed(ctx)); err != nil {
			t.Fatal(err)
		}
		probe(h, root)
	case "prepared child":
		probe(h, h.prepare(root, "worker"))
	case "closed child":
		child := h.prepare(root, "worker")
		if err := child.Close(ctx); err != nil {
			t.Fatal(err)
		}
		probe(h, child)
	case "deleted child":
		child := h.prepare(root, "worker")
		if err := child.Delete(ctx); err != nil {
			t.Fatal(err)
		}
		probe(h, child)
	case "deleting child":
		h.models["root"].then(replies("ready"), receiving(t, replies("noted"), "<background-result"))
		h.models["worker"].then(blocksPastCancel(release))
		if _, err := h.start(root, "begin").Wait(ctx); err != nil {
			t.Fatal(err)
		}
		child := h.prepare(root, "worker")
		h.start(child, "work")
		synctest.Wait()
		deleted := make(chan error, 1)
		go func() { deleted <- child.Delete(ctx) }()
		synctest.Wait()
		probe(h, child)
		unblock()
		if err := <-deleted; err != nil {
			t.Fatal(err)
		}
	case "child at capacity", "queued child at capacity":
		h.models["root"].then(replies("ready"))
		h.models["worker"].then(replies("ok"))
		h.models["occupier"].then(blocksUntilCanceled)
		child := h.prepare(root, "worker")
		if _, err := h.start(root, "go").Wait(ctx); err != nil {
			t.Fatal(err)
		}
		if err := root.WaitIdle(ctx); err != nil {
			t.Fatal(err)
		}
		h.start(h.prepare(root, "occupier"), "occupy")
		synctest.Wait()
		if err := root.SetWorkLimits(sdk.WorkLimits{MaxSubagentTasks: 1}); err != nil {
			t.Fatal(err)
		}
		if state == "queued child at capacity" {
			queued := "waits for capacity"
			if _, err := child.Submit(ctx, sdk.Operation{Input: &sdk.UserMessage{Text: queued}}); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
		}
		probe(h, child)
	case "child of failed parent":
		h.models["root"].then(failsWith(errProviderFailed))
		h.models["worker"].then(replies("ok"))
		child := h.prepare(root, "worker")
		if _, err := h.start(root, "go").Wait(ctx); !errors.Is(err, errProviderFailed) {
			t.Fatalf("failing parent: %v", err)
		}
		if err := root.WaitIdle(ctx); err != nil {
			t.Fatal(err)
		}
		probe(h, child)
	default:
		t.Fatalf("unknown state %q", state)
	}
	synctest.Wait()
	for _, scripted := range h.models {
		scripted.settled()
	}
}

type admissionProbe func(h *stateHarness, a *sdk.Session) error

var admissionProbes = map[string]admissionProbe{
	"Start": func(h *stateHarness, a *sdk.Session) error {
		tasks := len(a.Tasks())
		task, err := a.StartInputTask(sdk.UserMessage{Text: "next"})
		if admitted := len(a.Tasks()) - tasks; (err == nil) != (task != nil) || (err == nil) != (admitted == 1) {
			h.t.Errorf("start returned task=%v with %v and admitted %d tasks", task != nil, err, admitted)
		}
		return err
	},
	"EditContext": func(h *stateHarness, a *sdk.Session) error {
		ran := false
		err := a.EditContext(h.ctx, func(sdk.ContextEditContext) error { ran = true; return nil })
		if ran != (err == nil) {
			h.t.Errorf("edit callback ran=%v with result %v", ran, err)
		}
		return err
	},
	"DeliverPending": func(h *stateHarness, a *sdk.Session) error {
		before := a.History()
		saved, err := a.DeliverPending(h.ctx)
		if saved != 0 {
			h.t.Errorf("delivery saved %d messages from an empty inbox", saved)
		}
		if err != nil && !reflect.DeepEqual(before, a.History()) {
			h.t.Errorf("rejected delivery changed history")
		}
		return err
	},
	"Spawn": func(h *stateHarness, a *sdk.Session) error {
		children, err := a.Spawn(sdk.SpawnRequest{Name: h.spawnName(a), Instruction: "wait"})
		if (err == nil) != (len(children) == 1) {
			h.t.Errorf("spawn returned %d children with %v", len(children), err)
		}
		return err
	},
	"PrepareChildren": func(h *stateHarness, a *sdk.Session) error {
		children, err := a.PrepareChildren(sdk.SpawnRequest{Name: h.spawnName(a), Instruction: "wait"})
		if (err == nil) != (len(children) == 1) {
			h.t.Errorf("prepare returned %d children with %v", len(children), err)
		}
		return err
	},
	"Fork": func(h *stateHarness, a *sdk.Session) error {
		child, err := a.Fork()
		if (err == nil) != (child != nil) {
			h.t.Errorf("fork returned child=%v with %v", child != nil, err)
		}
		return err
	},
	"Submit": func(h *stateHarness, a *sdk.Session) error {
		message := "queued follow-up"
		handle, err := a.Submit(h.ctx, sdk.Operation{Input: &sdk.UserMessage{Text: message}})
		if (err == nil) != (handle != nil) {
			h.t.Errorf("submit returned handle=%v with %v", handle != nil, err)
		}
		return err
	},
	"Update": func(h *stateHarness, a *sdk.Session) error {
		prompt := "updated in state " + h.state
		handle, err := a.Update(h.ctx, sdk.AgentUpdate{Parameters: sdk.AgentParametersUpdate{SystemPrompt: &prompt}})
		if (err == nil) != (handle != nil) {
			h.t.Errorf("update returned handle=%v with %v", handle != nil, err)
		}
		if err != nil || !appliesUpdateImmediately[h.state] {
			return err
		}
		if task, err := handle.Wait(h.ctx); task != nil || err != nil || a.Parameters().SystemPrompt != prompt {
			h.t.Errorf("idle update: task=%v err=%v prompt=%q", task != nil, err, a.Parameters().SystemPrompt)
		}
		return nil
	},
	"Observe": func(h *stateHarness, a *sdk.Session) error {
		subscription, err := a.Observe(h.ctx)
		if subscription != nil {
			subscription.Close()
		}
		return err
	},
	"RegisterSystemNotice": func(h *stateHarness, a *sdk.Session) error {
		notice, err := a.RegisterSystemNotice(sdk.SystemNoticeSpec{Key: "probe", Text: "probe"})
		if notice != nil {
			notice.Close()
		}
		return err
	},
	"StartTool": func(h *stateHarness, a *sdk.Session) error {
		run, err := a.StartTool("hold", json.RawMessage(`{}`))
		if (err == nil) != (run != nil) {
			h.t.Errorf("tool start returned run=%v with %v", run != nil, err)
		}
		return err
	},
	"Send": func(h *stateHarness, a *sdk.Session) error {
		_, err := a.Send(h.ctx, h.sink.ID(), messaging.Outgoing{Body: "probe"})
		return err
	},
}

// An agent that is idle and healthy applies a configuration update without a
// task, including a prepared child that has never started.
var appliesUpdateImmediately = map[string]bool{"idle": true, "stopped": true, "prepared child": true, "child of failed parent": true}

// Queued input becomes a task as soon as the agent can run it.
var runsQueuedInput = map[string]bool{"idle": true, "editing": true, "delivering": true, "child of failed parent": true}

// Every host operation must classify an agent's state the same way. Columns
// that need an idle agent are Start, EditContext, DeliverPending, Spawn,
// PrepareChildren and Fork; Submit and Update queue work; the rest only require
// an open agent. A reserved agent is busy before it is failed, and a failed
// agent is failed before it is stopped.
func TestAdmissionByAgentState(t *testing.T) {
	idleOps := []string{"Start", "EditContext", "DeliverPending", "Spawn", "PrepareChildren", "Fork"}
	queueOps := []string{"Submit", "Update"}
	openOps := []string{"Observe", "RegisterSystemNotice", "StartTool", "Send"}
	row := func(idle, queued, open error) map[string]error {
		want := make(map[string]error)
		for _, op := range idleOps {
			want[op] = idle
		}
		for _, op := range queueOps {
			want[op] = queued
		}
		for _, op := range openOps {
			want[op] = open
		}
		return want
	}
	with := func(want map[string]error, overrides map[string]error) map[string]error {
		for op, err := range overrides {
			want[op] = err
		}
		return want
	}
	closed, deleted := sdk.ErrSessionClosed, sdk.ErrAgentDeleted
	for state, want := range map[string]map[string]error{
		"idle":    row(nil, nil, nil),
		"stopped": with(row(nil, nil, nil), map[string]error{"DeliverPending": sdk.ErrAgentStopped, "Submit": sdk.ErrAgentStopped}),
		"failed":  row(sdk.ErrAgentFailed, sdk.ErrAgentFailed, nil),
		"busy":    row(sdk.ErrBusy, nil, nil),
		// A task that has been canceled but not yet ended still owns the agent.
		"canceling":             with(row(sdk.ErrBusy, nil, nil), map[string]error{"Submit": sdk.ErrAgentStopped}),
		"editing":               row(sdk.ErrBusy, nil, nil),
		"delivering":            row(sdk.ErrBusy, nil, nil),
		"failed while reserved": row(sdk.ErrBusy, sdk.ErrAgentFailed, nil),
		"failed and stopped":    row(sdk.ErrAgentFailed, sdk.ErrAgentFailed, nil),
		"closed":                row(closed, closed, closed),
		// Root deletion also closes the session, and session-scoped admission
		// then reports the closed session rather than the deleted agent.
		"deleted": with(row(deleted, deleted, deleted), map[string]error{
			"EditContext": closed, "Spawn": closed, "PrepareChildren": closed, "Fork": closed, "Observe": closed, "RegisterSystemNotice": closed,
		}),
		"prepared child":           with(row(nil, nil, nil), map[string]error{"Start": sdk.ErrParentNotStarted, "Submit": sdk.ErrNotStarted}),
		"queued child at capacity": with(row(nil, nil, nil), map[string]error{"Start": sdk.ErrBusy}),
		"child of failed parent":   with(row(nil, nil, nil), map[string]error{"Start": sdk.ErrAgentFailed}),
		"closed child":             row(closed, closed, closed),
		"deleted child":            row(deleted, deleted, deleted),
	} {
		for name, wantErr := range want {
			t.Run(state+"/"+name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					inAgentState(t, state, false, func(h *stateHarness, a *sdk.Session) {
						if wantErr == nil && (name == "Start" || name == "Submit" && runsQueuedInput[state]) {
							h.modelOf(a).then(blocksUntilCanceled)
						}
						if err := admissionProbes[name](h, a); !errors.Is(err, wantErr) {
							t.Errorf("got %v, want %v", err, wantErr)
						}
					})
				})
			})
		}
	}
}

// Snapshot, Closed and WaitIdle observe the same state the admission paths
// classify. WaitIdle with an expired context reports whether it would block.
// The rows with two conditions at once fix the status precedence: deleting over
// running, running over failed and stopped, failed over stopped.
func TestObservedStatusByAgentState(t *testing.T) {
	for _, test := range []struct {
		state  string
		status sdk.AgentStatus
		closed bool
		busy   bool
	}{
		{"idle", sdk.AgentIdle, false, false},
		{"stopped", sdk.AgentStopped, false, false},
		{"failed", sdk.AgentFailed, false, false},
		{"busy", sdk.AgentRunning, false, true},
		{"canceling", sdk.AgentRunning, false, true},
		{"editing", sdk.AgentIdle, false, true},
		{"delivering", sdk.AgentIdle, false, true},
		{"failed while reserved", sdk.AgentFailed, false, true},
		{"failing task", sdk.AgentRunning, false, true},
		{"failed and stopped", sdk.AgentFailed, false, false},
		{"closed", sdk.AgentIdle, true, false},
		{"deleted", sdk.AgentDeleted, true, false},
		{"prepared child", sdk.AgentIdle, false, false},
		{"queued child at capacity", sdk.AgentIdle, false, true},
		{"child of failed parent", sdk.AgentIdle, false, false},
		{"closed child", sdk.AgentIdle, true, false},
		{"deleting child", sdk.AgentDeleting, true, true},
		{"deleted child", sdk.AgentDeleted, true, false},
	} {
		t.Run(test.state, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				expired, cancel := context.WithCancel(t.Context())
				cancel()
				inAgentState(t, test.state, false, func(h *stateHarness, a *sdk.Session) {
					if status := a.Snapshot().Status; status != test.status {
						t.Errorf("status = %s, want %s", status, test.status)
					}
					if closed := a.Closed(); closed != test.closed {
						t.Errorf("closed = %v, want %v", closed, test.closed)
					}
					err := a.WaitIdle(expired)
					if busy := errors.Is(err, context.Canceled); busy != test.busy || (!busy && err != nil) {
						t.Errorf("idle wait = %v, want busy=%v", err, test.busy)
					}
					if a != h.root && test.busy && !errors.Is(h.root.WaitIdle(expired), context.Canceled) {
						t.Error("root idle wait ignores a busy child")
					}
				})
			})
		})
	}
}

// A child's direct Start waits for its parent's first start. Three starts are
// exempt: a host-supervised assignment, a follow-up to a child that has already
// run, and the start of a fork. None is exempt from a failed parent.
func TestChildStartParentGate(t *testing.T) {
	t.Run("supervised assignment then follow-up", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := newStateHarness(t, "parent gate", false)
			child := h.prepare(h.root, "worker")
			if _, err := child.StartInputTask(sdk.UserMessage{Text: "direct"}); !errors.Is(err, sdk.ErrParentNotStarted) {
				t.Fatalf("direct start before the parent: %v", err)
			}
			h.models["worker"].then(replies("assigned result"))
			task, err := child.StartAssignment("assigned")
			if err != nil {
				t.Fatal(err)
			}
			if result, err := task.Wait(h.ctx); err != nil || result.Text != "assigned result" {
				t.Fatalf("supervised assignment: %+v %v", result, err)
			}
			synctest.Wait()
			if calls, history := h.models["root"].count(), h.root.History().Len(); calls != 0 || history != 0 {
				t.Fatalf("supervised result reached the coordinator that never started: model calls=%d history=%d", calls, history)
			}

			h.models["worker"].then(replies("follow-up result"))
			h.models["root"].then(receiving(t, replies("noted"), "<background-result", "follow-up result"))
			if _, err := h.start(child, "follow-up").Wait(h.ctx); err != nil {
				t.Fatalf("follow-up to a started child: %v", err)
			}
			if err := h.root.WaitIdle(h.ctx); err != nil {
				t.Fatal(err)
			}
			for _, scripted := range h.models {
				scripted.settled()
			}
		})
	})
	t.Run("fork", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := newStateHarness(t, "parent gate", false)
			fork, err := h.root.Fork()
			if err != nil {
				t.Fatal(err)
			}
			h.models["root"].then(replies("fork result"), receiving(t, replies("noted"), "<background-result", "fork result"))
			task, err := fork.StartInputTask(sdk.UserMessage{Text: "fork work"})
			if err != nil {
				t.Fatalf("fork start before the parent: %v", err)
			}
			if result, err := task.Wait(h.ctx); err != nil || result.Text != "fork result" {
				t.Fatalf("fork task: %+v %v", result, err)
			}
			if err := h.root.WaitIdle(h.ctx); err != nil {
				t.Fatal(err)
			}
			for _, scripted := range h.models {
				scripted.settled()
			}
		})
	})
	t.Run("failed parent", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			inAgentState(t, "child of failed parent", false, func(h *stateHarness, a *sdk.Session) {
				if task, err := a.StartAssignment("assigned"); task != nil || !errors.Is(err, sdk.ErrAgentFailed) {
					t.Fatalf("supervised assignment under a failed parent: task=%v err=%v", task != nil, err)
				}
			})
		})
	})
}

// SetWorkLimits and NewID act on the whole session, so they report the closed
// session whichever way the root ended.
func TestSetWorkLimitsAfterShutdown(t *testing.T) {
	for state, want := range map[string]error{"idle": nil, "closed": sdk.ErrSessionClosed, "deleted": sdk.ErrSessionClosed} {
		t.Run(state, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				inAgentState(t, state, false, func(_ *stateHarness, a *sdk.Session) {
					if err := a.SetWorkLimits(sdk.WorkLimits{MaxSubagentTasks: 2}); !errors.Is(err, want) {
						t.Errorf("work limits: got %v, want %v", err, want)
					}
					if _, err := a.NewID(t.Context(), "probe"); !errors.Is(err, want) {
						t.Errorf("new ID: got %v, want %v", err, want)
					}
				})
			})
		})
	}
}

// Start wakes every hibernated agent it starts, itself included, so agents that
// hibernated with a conversation run from their saved history. Admission limits
// are checked before any wake: a rejected start leaves every agent asleep and
// unread. A wake that fails partway leaves the agents woken before it resident
// but untasked, and a retried Start runs them all.
func TestStartWakesHibernatedAgents(t *testing.T) {
	type hibernatedTeam struct {
		root       *sdk.Session
		children   []*sdk.Session
		rootModel  *scriptedModel
		childModel *scriptedModel
		reads      func() int
		failRead   func(agentID string, err error)
	}
	// prepare gives the root and its workers prepared children a context note
	// each and lets them all hibernate.
	prepare := func(t *testing.T, workers int) hibernatedTeam {
		var mu sync.Mutex
		saved := make(map[string][]sdk.CheckpointMessage)
		failures := make(map[string]error)
		reads := 0
		rootModel, childModel := newScriptedModel(t, "root"), newScriptedModel(t, "worker")
		root, err := sdk.NewSession(t.Context(), &sdk.Agent{
			Parameters: agentctx.AgentParameters{Model: rootModel},
			Subagents:  []*sdk.Agent{{Name: "worker", Description: "worker", Parameters: agentctx.AgentParameters{Model: childModel}}},
		}, sdk.SessionConfig{
			WorkingDir: t.TempDir(),
			Checkpoint: func(c sdk.Checkpoint) error {
				mu.Lock()
				defer mu.Unlock()
				if c.Context != nil {
					saved[c.Context.AgentID] = append(saved[c.Context.AgentID], c.Context.Messages...)
				}
				return nil
			},
			Hibernation: sdk.HibernationConfig{IdleTimeout: time.Hour, ReadContext: func(_ context.Context, _, agentID string) ([]sdk.CheckpointMessage, error) {
				mu.Lock()
				defer mu.Unlock()
				reads++
				if err := failures[agentID]; err != nil {
					delete(failures, agentID)
					return nil, err
				}
				return append([]sdk.CheckpointMessage(nil), saved[agentID]...), nil
			}},
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = root.Close(context.Background()) })
		requests := make([]sdk.SpawnRequest, workers)
		for i := range requests {
			requests[i] = sdk.SpawnRequest{Name: "worker", Instruction: "wait"}
		}
		children, err := root.Spawn(requests...)
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range append([]*sdk.Session{root}, children...) {
			if err := a.EditContext(t.Context(), func(c sdk.ContextEditContext) error {
				_, err := c.Editor.AppendUser("prepared note")
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}
		time.Sleep(3 * time.Hour)
		for _, a := range append([]*sdk.Session{root}, children...) {
			if !a.Snapshot().Hibernated {
				t.Fatalf("agent %s is resident after three idle hours", a.ID())
			}
		}
		return hibernatedTeam{root: root, children: children, rootModel: rootModel, childModel: childModel,
			reads: func() int {
				mu.Lock()
				defer mu.Unlock()
				return reads
			},
			failRead: func(agentID string, err error) {
				mu.Lock()
				defer mu.Unlock()
				failures[agentID] = err
			},
		}
	}
	// runs starts the root and checks that every agent answers from its saved
	// history.
	runs := func(t *testing.T, team hibernatedTeam) {
		t.Helper()
		for range team.children {
			team.childModel.then(receiving(t, replies("worker done"), "prepared note", "wait"))
		}
		team.rootModel.then(receiving(t, replies("root done"), "prepared note", "go", "worker done"))
		task, err := team.root.StartInputTask(sdk.UserMessage{Text: "go"})
		if err != nil {
			t.Fatalf("start with hibernated agents: %v", err)
		}
		if result, err := task.Wait(t.Context()); err != nil || result.Text != "root done" {
			t.Fatalf("root task: %+v %v", result, err)
		}
		for _, child := range team.children {
			if result, err := child.Wait(t.Context()); err != nil || result.Text != "worker done" {
				t.Fatalf("child %s result: %+v %v", child.ID(), result, err)
			}
		}
		team.rootModel.settled()
		team.childModel.settled()
	}

	t.Run("runs from saved history", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			team := prepare(t, 1)
			runs(t, team)
			if reads := team.reads(); reads != 2 {
				t.Errorf("context reads = %d, want one for the root and one for the child", reads)
			}
		})
	})
	t.Run("capacity limit rejects before waking", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			team := prepare(t, 2)
			if err := team.root.SetWorkLimits(sdk.WorkLimits{MaxSubagentTasks: 1}); err != nil {
				t.Fatal(err)
			}
			if task, err := team.root.StartInputTask(sdk.UserMessage{Text: "go"}); task != nil || !errors.Is(err, sdk.ErrWorkCapacity) {
				t.Fatalf("start over the subagent limit: task=%v err=%v", task != nil, err)
			}
			if tasks := len(team.root.Tasks()); tasks != 0 || team.reads() != 0 {
				t.Fatalf("rejected start changed state: tasks=%d context reads=%d", tasks, team.reads())
			}
			for _, a := range append([]*sdk.Session{team.root}, team.children...) {
				if !a.Snapshot().Hibernated {
					t.Errorf("rejected start woke agent %s", a.ID())
				}
			}
		})
	})
	t.Run("wake failure partway", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			team := prepare(t, 2)
			failure := errors.New("context store unavailable")
			team.failRead(team.children[1].ID(), failure)
			if task, err := team.root.StartInputTask(sdk.UserMessage{Text: "go"}); task != nil || !errors.Is(err, failure) {
				t.Fatalf("start with a failing wake: task=%v err=%v", task != nil, err)
			}
			if tasks := len(team.root.Tasks()); tasks != 0 {
				t.Fatalf("failed wake started %d tasks", tasks)
			}
			for _, a := range []*sdk.Session{team.root, team.children[0]} {
				if snapshot := a.Snapshot(); snapshot.Hibernated || snapshot.Status != sdk.AgentIdle {
					t.Errorf("agent %s woken before the failure: hibernated=%v status=%v", a.ID(), snapshot.Hibernated, snapshot.Status)
				}
			}
			if snapshot := team.children[1].Snapshot(); !snapshot.Hibernated || !strings.Contains(snapshot.ResidencyError, failure.Error()) {
				t.Errorf("failed child: hibernated=%v residency error=%q", snapshot.Hibernated, snapshot.ResidencyError)
			}
			runs(t, team)
		})
	})
}
