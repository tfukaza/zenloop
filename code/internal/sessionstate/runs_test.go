package sessionstate

import (
	"encoding/json"
	"testing"

	"github.com/tfukaza/zenloop/code/api"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/work"
)

func TestRecoverRunRetainsAgentIdentity(t *testing.T) {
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
		Change: sdk.Checkpoint{SessionID: id, Agent: &sdk.AgentCheckpoint{ID: id, ForkKind: sdk.ForkNone}},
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
	agent := &sdk.AgentCheckpoint{ID: id, ForkKind: sdk.ForkNone, Status: sdk.AgentRunning, RunStatus: work.Running}
	if err := store.append(sdk.Checkpoint{SessionID: id, Agent: agent}); err != nil {
		t.Fatal(err)
	}
	// The prior writer stopped after SDK admission and before completing the step.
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
		len(run.Steps[0].AgentIDs) != 1 || run.Steps[0].AgentIDs[0] != id {
		t.Fatalf("recovery lost admitted agent: %+v", run.Steps)
	}
	persisted, _, _, err := reopened.Run(t.Context(), id)
	if err != nil || persisted.Status != api.RunInterrupted {
		t.Fatalf("interruption was not committed: %+v, %v", persisted, err)
	}
}

func TestJournalMetadataRejectsInvalidForkKind(t *testing.T) {
	t.Setenv("ZENLOOP_STATE_DIR", t.TempDir())
	for _, kind := range []sdk.ForkKind{"", "unknown", sdk.ForkFromRootDefinition} {
		t.Run(string(kind), func(t *testing.T) {
			store, err := Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = store.Close() })
			const id = "run-example"
			payload, err := json.Marshal(record{
				Recipe: json.RawMessage(`{}`),
				Change: sdk.Checkpoint{SessionID: id, Agent: &sdk.AgentCheckpoint{ID: id, ForkKind: kind}},
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := store.log.Create(id, payload); err != nil {
				t.Fatal(err)
			}
			if _, err := store.AgentMetadata(t.Context(), id); err == nil {
				t.Fatalf("metadata replay accepted root fork kind %q", kind)
			}
		})
	}
}
