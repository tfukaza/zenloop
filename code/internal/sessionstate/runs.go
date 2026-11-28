package sessionstate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/code/api"
	"github.com/tfukaza/zenloop/sdk"
)

// RunRecord represents either admission, one step update, or the terminal outcome.
type RunRecord struct {
	Start       *api.Run        `json:"start,omitempty"`
	Key         string          `json:"key,omitempty"`
	Fingerprint string          `json:"fingerprint,omitempty"`
	Program     json.RawMessage `json:"program,omitempty"`
	Step        *api.RunStep    `json:"step,omitempty"`
	Status      api.RunStatus   `json:"status,omitempty"`
	Text        string          `json:"text,omitempty"`
	Output      json.RawMessage `json:"output,omitempty"`
	Error       string          `json:"error,omitempty"`
}

// CreateRun atomically publishes the run admission with the initial session.
func (s *Store) CreateRun(ctx context.Context, recipe json.RawMessage, setup code.SessionSetup, run *RunRecord) (*sdk.Session, error) {
	return s.create(ctx, recipe, setup, run)
}

// AppendRun commits a step or terminal outcome.
func (s *Store) AppendRun(id string, entry RunRecord) error {
	raw, err := json.Marshal(record{Run: &entry})
	if err != nil {
		return err
	}
	return s.log.Append(id, raw)
}

// Run reads only run records and projects their committed state.
func (s *Store) Run(ctx context.Context, id string) (api.Run, string, string, error) {
	var run api.Run
	var key, fingerprint string
	stepIndices := map[string]int{}
	pending := map[string]int{}
	seenTask := map[string]bool{}
	noRun := errors.New("ordinary session")
	first := true
	err := s.log.Visit(ctx, id, func(raw json.RawMessage) error {
		var entry struct {
			Run    *RunRecord `json:"run"`
			Change struct {
				Task *sdk.TaskCheckpoint `json:"task"`
			} `json:"change"`
		}
		if err := json.Unmarshal(raw, &entry); err != nil {
			return err
		}
		if first {
			first = false
			if entry.Run == nil {
				return noRun
			}
		}
		if entry.Run == nil {
			task := entry.Change.Task
			if task != nil && task.Status == sdk.TaskRunning && !seenTask[task.Info.ID] {
				seenTask[task.Info.ID] = true
				if index, ok := pending[task.Info.AgentID]; ok {
					run.Steps[index].TaskIDs = append(run.Steps[index].TaskIDs, task.Info.ID)
					delete(pending, task.Info.AgentID)
				}
			}
			return nil
		}
		e := entry.Run
		switch {
		case e.Start != nil:
			run, key, fingerprint = *e.Start, e.Key, e.Fingerprint
		case run.ID == "":
			return fmt.Errorf("run record without admission in session %s", id)
		case e.Step != nil:
			index, exists := stepIndices[e.Step.Path]
			if !exists {
				index = len(run.Steps)
				stepIndices[e.Step.Path] = index
				run.Steps = append(run.Steps, *e.Step)
			} else {
				prior := run.Steps[index]
				if len(e.Step.TaskIDs) == 0 {
					e.Step.TaskIDs = prior.TaskIDs
				}
				run.Steps[index] = *e.Step
			}
			for _, agent := range e.Step.AgentIDs {
				if e.Step.Status == api.RunRunning && len(e.Step.TaskIDs) == 0 {
					pending[agent] = index
				} else {
					delete(pending, agent)
				}
			}
		case e.Status.Terminal():
			run.Status, run.Text, run.Output, run.Error = e.Status, e.Text, e.Output, e.Error
		default:
			return fmt.Errorf("invalid run record in session %s", id)
		}
		return nil
	})
	if errors.Is(err, noRun) {
		err = nil
	}

	if err == nil && run.Status == api.RunInterrupted {
		for i := range run.Steps {
			if run.Steps[i].Status == api.RunRunning {
				run.Steps[i].Status = api.RunInterrupted
			}
		}
	}
	return run, key, fingerprint, err
}

// RecoverRun marks a run interrupted when the current writer acquired the
// project after its previous owner stopped.
func (s *Store) RecoverRun(ctx context.Context, id string) (api.Run, string, string, error) {
	run, key, fingerprint, err := s.Run(ctx, id)
	if err != nil || run.Status != api.RunRunning {
		return run, key, fingerprint, err
	}
	if err := s.AppendRun(id, RunRecord{Status: api.RunInterrupted, Error: "previous owner stopped before the run settled"}); err != nil {
		return run, key, fingerprint, err
	}
	return s.Run(ctx, id)
}
