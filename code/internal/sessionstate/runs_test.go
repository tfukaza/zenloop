package sessionstate

import (
	"encoding/json"
	"testing"

	"github.com/tfukaza/zenloop/code/api"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/work"
)

func TestRecoverRunCorrelatesTaskCommittedBeforeStepUpdate(t *testing.T) {
	t.Setenv("ZENLOOP_STATE_DIR", t.TempDir())
	project := t.TempDir()
	store, err := Open(project)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	const id = "run-example"
	initial, err := json.Marshal(record{
		Recipe: json.RawMessage(`{}`),
		Change: sdk.Checkpoint{SessionID: id, Agent: &sdk.AgentCheckpoint{ID: id}},
		Run:    &RunRecord{Start: &api.Run{ID: id, SessionID: id, Status: api.RunRunning}, Key: "key", Fingerprint: "fingerprint"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.log.Create(id, initial); err != nil {
		t.Fatal(err)
	}
	if err := store.AppendRun(id, RunRecord{Step: &api.RunStep{Path: "/invoke", Status: api.RunRunning, AgentIDs: []string{id}}}); err != nil {
		t.Fatal(err)
	}
	task := &sdk.TaskCheckpoint{Info: work.Info{ID: "task-example", AgentID: id}, Status: sdk.TaskRunning}
	if err := store.append(sdk.Checkpoint{SessionID: id, Task: task}); err != nil {
		t.Fatal(err)
	}
	// The prior writer stopped after SDK admission and before recording the step's task ID.
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(project)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	run, key, fingerprint, err := reopened.RecoverRun(t.Context(), id)
	if err != nil || run.Status != api.RunInterrupted || key != "key" || fingerprint != "fingerprint" {
		t.Fatalf("unexpected recovery %+v %q %q %v", run, key, fingerprint, err)
	}
	if len(run.Steps) != 1 || run.Steps[0].Status != api.RunInterrupted ||
		len(run.Steps[0].TaskIDs) != 1 || run.Steps[0].TaskIDs[0] != "task-example" {
		t.Fatalf("recovery lost admitted task: %+v", run.Steps)
	}
	persisted, _, _, err := reopened.Run(t.Context(), id)
	if err != nil || persisted.Status != api.RunInterrupted {
		t.Fatalf("interruption was not committed: %+v, %v", persisted, err)
	}
}
