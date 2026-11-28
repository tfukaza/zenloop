package workflow_test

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
	"github.com/tfukaza/zenloop/sdk/workflow"
)

type fakeModel struct{ calls atomic.Int32 }

func (*fakeModel) ModelID() string { return "fixture" }
func (m *fakeModel) Generate(context.Context, model.Request) (model.Response, error) {
	m.calls.Add(1)
	return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "reviewed"}), StopReason: model.Complete}, nil
}

func TestRunResolvesDefinitionsAndReportsAdmissionOrder(t *testing.T) {
	document := `version: 1
kind: Workflow
name: review
steps:
  - name: inspect
    invoke:
      definition: reviewer
      instruction: Review.
output:
  report: steps.inspect.text
`
	flow, err := workflow.Load(strings.NewReader(document))
	if err != nil {
		t.Fatal(err)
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
			p := agentctx.AgentParameters{Model: m}
			s, err := sdk.NewSession(t.Context(), &sdk.Agent{Parameters: p, Subagents: []*sdk.Agent{{Name: "reviewer", Description: "Reviews work", Parameters: p}}}, sdk.SessionConfig{})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := s.Close(context.Background()); err != nil {
					t.Error(err)
				}
			})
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
	program := &workflow.Program{Root: "workflow", Targets: map[string]workflow.RunTarget{
		"workflow": {Workflow: &workflow.Workflow{Steps: []workflow.Step{{Name: "step", Invoke: &workflow.Invoke{Definition: "agent"}}}}},
		"agent":    {Agent: "reviewer"},
	}}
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
