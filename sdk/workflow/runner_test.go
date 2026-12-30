package workflow_test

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
)

type fakeModel struct{ calls atomic.Int32 }

func (*fakeModel) ModelID() string { return "fixture" }
func (m *fakeModel) Generate(context.Context, model.Request) (model.Response, error) {
	m.calls.Add(1)
	return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "reviewed"}), StopReason: model.Complete}, nil
}

func TestRunResolvesDefinitionsAndReportsAdmissionOrder(t *testing.T) {
	flow := workflow.Workflow{
		Name:   "review",
		Steps:  []workflow.Step{{Name: "inspect", Invoke: &workflow.Invoke{Definition: "reviewer", Instruction: "Review."}}},
		Output: map[string]string{"report": "steps.inspect.text"},
	}
	program, err := workflow.Compile(t.Context(), "memory:review", flow, func(_ context.Context, source, ref string) (string, workflow.RunTarget, error) {
		if source != "memory:review" || ref != "reviewer" {
			t.Fatalf("unexpected reference %s: %s", source, ref)
		}
		return "memory:reviewer", workflow.RunTarget{Agent: "reviewer"}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if flow.Steps[0].Invoke.Definition != "reviewer" {
		t.Fatal("Compile mutated input")
	}
	for _, failAdmission := range []bool{false, true} {
		t.Run(map[bool]string{false: "success", true: "recording failure"}[failAdmission], func(t *testing.T) {
			m := &fakeModel{}
			s := reviewerSession(t, t.Context(), m)
			stopped := errors.New("recording failed")
			sawAgents, sawTasks := false, false
			runner := workflow.NewRunner(s, func(update workflow.Progress) error {
				if len(update.AgentIDs) > 0 && len(update.TaskIDs) == 0 {
					sawAgents = true
					if failAdmission {
						return stopped
					}
					update.AgentIDs[0] = "changed by observer"
				}
				if len(update.TaskIDs) > 0 {
					if !sawAgents || update.AgentIDs[0] == "changed by observer" {
						t.Error("incorrect or mutable admission update")
					}
					sawTasks = true
				}
				return nil
			})
			out, err := runner.Run(t.Context(), program, nil)
			if failAdmission {
				if !errors.Is(err, stopped) || m.calls.Load() != 0 || sawTasks || !sawAgents || len(s.Agents()) != 1 {
					t.Fatalf("admission ran: %v, %d calls", err, m.calls.Load())
				}
			} else if err != nil || out["report"] != "reviewed" || !sawTasks {
				t.Fatalf("run returned %v, %v", out, err)
			}
		})
	}
}

func TestRunRejectsInvalidPrograms(t *testing.T) {
	for _, tc := range []struct {
		name       string
		step       workflow.Step
		diagnostic string
	}{
		{"missing operation", workflow.Step{Name: "step"}, "exactly one"},
		{"missing target", workflow.Step{Name: "step", Invoke: &workflow.Invoke{Definition: "elsewhere"}}, "unknown definition"},
		{"cycle", workflow.Step{Name: "step", Invoke: &workflow.Invoke{Definition: "root"}}, "composition cycle"},
		{"team reuse", workflow.Step{Name: "step", Invoke: &workflow.Invoke{Definition: "team", Reuse: "slot"}}, "must resolve to Agent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runner := workflow.NewRunner(nil, nil)
			_, err := runner.Run(t.Context(), &workflow.Program{Root: "root", Targets: map[string]workflow.RunTarget{
				"root": {Workflow: &workflow.Workflow{Steps: []workflow.Step{tc.step}}},
				"team": {Agent: "lead", Members: []sdk.SpawnRequest{}},
			}}, nil)
			if err == nil || !strings.Contains(err.Error(), tc.diagnostic) {
				t.Fatalf("unexpected validation error: %v", err)
			}
		})
	}
}

type blockingModel struct {
	started  chan struct{}
	finished chan struct{}
}

func (*blockingModel) ModelID() string { return "blocking-fixture" }

func (m *blockingModel) Generate(ctx context.Context, _ model.Request) (model.Response, error) {
	close(m.started)
	<-ctx.Done()
	close(m.finished)
	return model.Response{}, ctx.Err()
}

func TestRecordingFailureJoinsRunningAssignment(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	m := &blockingModel{make(chan struct{}), make(chan struct{})}
	session := reviewerSession(t, ctx, m)
	program := reviewerProgram(workflow.Step{Name: "step", Invoke: &workflow.Invoke{Definition: "agent"}})
	want := errors.New("step could not be saved")
	runner := workflow.NewRunner(session, func(event workflow.Progress) error {
		if len(event.TaskIDs) == 0 {
			return nil
		}
		select {
		case <-m.started:
			return want
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	if _, err := runner.Run(ctx, program, nil); !errors.Is(err, want) {
		t.Fatalf("run returned %v", err)
	}
	select {
	case <-m.finished:
	default:
		t.Fatal("runner returned before model cancellation completed")
	}
	if len(session.Agents()) != 1 || session.Closed() {
		t.Fatal("failed assignment left a child or closed the host root")
	}
}

func TestOutcome(t *testing.T) {
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	expired, release := context.WithDeadline(t.Context(), time.Unix(0, 0))
	defer release()
	failure := errors.New("model unavailable")
	exhausted := fmt.Errorf("/loop: %w", workflow.ErrExhausted)
	for _, tc := range []struct {
		name    string
		ctx     context.Context
		err     error
		status  workflow.Status
		message string
	}{
		{"success", t.Context(), nil, workflow.Succeeded, ""},
		{"failure", t.Context(), failure, workflow.Failed, "model unavailable"},
		{"exhausted repeat", t.Context(), exhausted, workflow.Unsuccessful, exhausted.Error()},
		{"canceled without error", canceled, nil, workflow.Canceled, "context canceled"},
		{"canceled after exhaustion", canceled, exhausted, workflow.Canceled, "context canceled"},
		{"deadline exceeded", expired, failure, workflow.Canceled, "context deadline exceeded"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, message := workflow.Outcome(tc.ctx, tc.err)
			if status != tc.status || message != tc.message {
				t.Fatalf("outcome = %q, %q", status, message)
			}
		})
	}
}

func TestNormalizeInputs(t *testing.T) {
	flow := &workflow.Workflow{Inputs: map[string]any{"patch": nil, "mode": "fast"}}
	if _, err := workflow.NormalizeInputs(flow, nil); err == nil || !strings.Contains(err.Error(), `required input "patch" is missing`) {
		t.Fatalf("a nil default is not required: %v", err)
	}
	if _, err := workflow.NormalizeInputs(flow, workflow.Values{"patch": "diff", "extra": 1}); err == nil || !strings.Contains(err.Error(), `undeclared input "extra"`) {
		t.Fatalf("undeclared input: %v", err)
	}
	supplied := workflow.Values{"patch": "diff"}
	inputs, err := workflow.NormalizeInputs(flow, supplied)
	if err != nil || inputs["patch"] != "diff" || inputs["mode"] != "fast" {
		t.Fatalf("defaulted inputs = %v, %v", inputs, err)
	}
	if _, changed := supplied["mode"]; changed {
		t.Fatal("NormalizeInputs changed the supplied values")
	}
	inputs, err = workflow.NormalizeInputs(flow, workflow.Values{"patch": "diff", "mode": "slow"})
	if err != nil || inputs["mode"] != "slow" {
		t.Fatalf("supplied inputs = %v, %v", inputs, err)
	}
}

type failingModel struct{ err error }

func (failingModel) ModelID() string { return "failing-fixture" }
func (m failingModel) Generate(context.Context, model.Request) (model.Response, error) {
	return model.Response{}, m.err
}

// stepLog records the updates of each step path. The runner calls its observer
// serially, so the map needs no lock.
type stepLog map[string][]workflow.Progress

func (l stepLog) observe(update workflow.Progress) error {
	l[update.Path] = append(l[update.Path], update)
	return nil
}

// terminal checks that a step was first reported running and returns its last update.
func (l stepLog) terminal(t *testing.T, path string, want workflow.Status) workflow.Progress {
	t.Helper()
	updates := l[path]
	if len(updates) < 2 || updates[0].Status != workflow.Running || updates[len(updates)-1].Status != want {
		t.Fatalf("step %s updates = %+v, want running then %s", path, updates, want)
	}
	return updates[len(updates)-1]
}

// reviewerProgram runs steps whose invocations of "agent" select the reviewer subagent.
func reviewerProgram(steps ...workflow.Step) *workflow.Program {
	return &workflow.Program{Root: "workflow", Targets: map[string]workflow.RunTarget{
		"workflow": {Workflow: &workflow.Workflow{Steps: steps}},
		"agent":    {Agent: "reviewer"},
	}}
}

func reviewerSession(t *testing.T, ctx context.Context, m model.Model) *sdk.Session {
	t.Helper()
	params := agentctx.AgentParameters{Model: m}
	session, err := sdk.NewSession(ctx, &sdk.Agent{
		Parameters: params,
		Subagents:  []*sdk.Agent{{Name: "reviewer", Description: "Reviews work", Parameters: params}},
	}, sdk.SessionConfig{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := session.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return session
}

func TestProgressReportsStepOutcomes(t *testing.T) {
	inspect := workflow.Step{Name: "inspect", Invoke: &workflow.Invoke{Definition: "agent", Instruction: "Review."}}

	t.Run("success", func(t *testing.T) {
		log := stepLog{}
		session := reviewerSession(t, t.Context(), &fakeModel{})
		if _, err := workflow.NewRunner(session, log.observe).Run(t.Context(), reviewerProgram(inspect), nil); err != nil {
			t.Fatal(err)
		}
		last := log.terminal(t, "/inspect", workflow.Succeeded)
		if last.Error != "" || !strings.Contains(string(last.Result), `"text":"reviewed"`) {
			t.Fatalf("final update = %+v", last)
		}
	})

	t.Run("exhausted repeat", func(t *testing.T) {
		log := stepLog{}
		session := reviewerSession(t, t.Context(), &fakeModel{})
		loop := workflow.Step{Name: "loop", Repeat: &workflow.Repeat{
			Limit: 2,
			Steps: []workflow.Step{{Name: "review", Invoke: &workflow.Invoke{Definition: "agent", Instruction: "Review."}}},
			Until: workflow.Condition{Value: "steps.review.text", Equals: "approved"},
		}}
		_, err := workflow.NewRunner(session, log.observe).Run(t.Context(), reviewerProgram(loop), nil)
		if !errors.Is(err, workflow.ErrExhausted) {
			t.Fatalf("run returned %v", err)
		}
		if last := log.terminal(t, "/loop", workflow.Unsuccessful); last.Error != workflow.ErrExhausted.Error() {
			t.Fatalf("final update = %+v", last)
		}
		log.terminal(t, "/loop/1/review", workflow.Succeeded)
		log.terminal(t, "/loop/2/review", workflow.Succeeded)
	})

	t.Run("model failure", func(t *testing.T) {
		log := stepLog{}
		session := reviewerSession(t, t.Context(), failingModel{errors.New("model unavailable")})
		_, err := workflow.NewRunner(session, log.observe).Run(t.Context(), reviewerProgram(inspect), nil)
		if err == nil || errors.Is(err, workflow.ErrExhausted) {
			t.Fatalf("run returned %v", err)
		}
		if last := log.terminal(t, "/inspect", workflow.Failed); !strings.Contains(last.Error, "model unavailable") {
			t.Fatalf("final update = %+v", last)
		}
	})

	t.Run("canceled run", func(t *testing.T) {
		parent, release := context.WithTimeout(t.Context(), 5*time.Second)
		defer release()
		m := &blockingModel{make(chan struct{}), make(chan struct{})}
		session := reviewerSession(t, parent, m)
		runContext, cancel := context.WithCancel(parent)
		defer cancel()
		log := stepLog{}
		runner := workflow.NewRunner(session, func(update workflow.Progress) error {
			_ = log.observe(update)
			if len(update.TaskIDs) == 0 || update.Status != workflow.Running {
				return nil
			}
			// The task is admitted: cancel only after its model call has started.
			select {
			case <-m.started:
				cancel()
				return nil
			case <-parent.Done():
				return parent.Err()
			}
		})
		_, err := runner.Run(runContext, reviewerProgram(inspect), nil)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("run returned %v", err)
		}
		if last := log.terminal(t, "/inspect", workflow.Canceled); last.Error != "context canceled" {
			t.Fatalf("final update = %+v", last)
		}
		select {
		case <-m.finished:
		default:
			t.Fatal("runner returned before model cancellation completed")
		}
		if session.Closed() {
			t.Fatal("canceled run closed the host session")
		}
	})
}
