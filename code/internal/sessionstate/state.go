// Package sessionstate owns the Code session journal schema.
package sessionstate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/code/api"
	"github.com/tfukaza/zenloop/code/internal/sessionlog"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/work"
)

// Store owns the journals for one project.
type Store struct {
	log *sessionlog.Store
}

// Saved contains committed session state and its reconstruction recipe.
type Saved struct {
	ID             string
	Recipe         json.RawMessage
	State          sdk.RestoreState
	Operations     map[sdk.OperationID]sdk.OperationCheckpoint
	OperationOrder []sdk.OperationID
}

type record struct {
	Recipe json.RawMessage `json:"recipe,omitempty"`
	Change sdk.Checkpoint  `json:"change"`
	Run    *RunRecord      `json:"run,omitempty"`
}

// Open takes exclusive ownership of a project's sessions.
func Open(project string) (*Store, error) {
	log, err := sessionlog.Open(project)
	if err != nil {
		return nil, err
	}
	return &Store{log}, nil
}

// Close releases the project's writer lock.
func (s *Store) Close() error { return s.log.Close() }

// Create saves a session's recipe and initial state before returning it.
func (s *Store) Create(ctx context.Context, recipe json.RawMessage, setup code.SessionSetup) (*sdk.Session, error) {
	return s.create(ctx, recipe, setup, nil)
}

func (s *Store) create(ctx context.Context, recipe json.RawMessage, setup code.SessionSetup, run *RunRecord) (*sdk.Session, error) {
	setup.Config.Hibernation.ReadContext = s.readContext
	setup.Config.Checkpoint = func(change sdk.Checkpoint) error {
		if recipe == nil {
			return s.append(change)
		}
		if run != nil {
			run.Start.ID, run.Start.SessionID = change.SessionID, change.SessionID
		}
		raw, err := json.Marshal(record{Recipe: recipe, Change: change, Run: run})
		if err != nil {
			return err
		}
		if err := s.log.Create(change.SessionID, raw); err != nil {
			return err
		}
		recipe = nil
		return nil
	}
	return sdk.NewSession(ctx, setup.Root, setup.Config)
}

// Restore updates the snapshot used to bind setup without starting execution.
func (s *Store) Restore(ctx context.Context, saved *Saved, setup code.SessionSetup) (*sdk.Session, error) {
	for _, change := range saved.Interrupt() {
		if err := s.append(change); err != nil {
			return nil, err
		}
	}
	setup.Config.Hibernation.ReadContext = s.readContext
	setup.Config.Checkpoint = s.append
	return sdk.RestoreSession(ctx, setup.Root, setup.Config, saved.State)
}

func (s *Store) append(change sdk.Checkpoint) error {
	data, err := json.Marshal(record{Change: change})
	if err != nil {
		return err
	}
	return s.log.Append(change.SessionID, data)
}

// IDs enumerates available journals without replaying history.
func (s *Store) IDs() ([]string, error) { return s.log.List() }

// Get reads a committed journal without reconstructing runtime bindings.
func (s *Store) Get(id string) (Saved, error) {
	return s.replay(context.Background(), id, replayOptions{})
}

// AgentMetadata reads committed agent definitions without retaining history or work.
func (s *Store) AgentMetadata(ctx context.Context, id string) ([]sdk.AgentCheckpoint, error) {
	saved, err := s.replay(ctx, id, replayOptions{metadataOnly: true})
	return saved.State.Agents, err
}

type replayOptions struct {
	contextAgent string
	metadataOnly bool
}

func (o replayOptions) includesContext(id string) bool {
	return !o.metadataOnly && (o.contextAgent == "" || o.contextAgent == id)
}

func (s *Store) replay(ctx context.Context, id string, options replayOptions) (Saved, error) {
	saved := Saved{ID: id}
	all := !options.metadataOnly && options.contextAgent == ""
	if all {
		saved.Operations = make(map[sdk.OperationID]sdk.OperationCheckpoint)
	}
	index := 0
	err := s.log.Visit(ctx, id, func(raw json.RawMessage) error {
		i := index
		index++
		var entry record
		if err := json.Unmarshal(raw, &entry); err != nil {
			return fmt.Errorf("session %q checkpoint %d: %w", id, i+1, err)
		}
		if entry.Run != nil && i != 0 {
			return nil
		}
		c := entry.Change
		if c.SessionID != id || (c.Agent == nil && len(c.CreatedAgents) == 0 && c.Context == nil && c.Operation == nil && c.Task == nil && c.Work == nil) {
			return fmt.Errorf("session %q checkpoint %d is invalid", id, i+1)
		}
		if i == 0 {
			if c.Agent == nil || c.Agent.ID != id || len(entry.Recipe) == 0 {
				return fmt.Errorf("session %q has an invalid initial checkpoint", id)
			}
			saved.Recipe = entry.Recipe
		}
		if c.Agent != nil {
			agent := *c.Agent
			if !options.includesContext(agent.ID) {
				agent.Messages = nil
			}
			if agent.ID == id && len(agent.Binding) != 0 {
				saved.Recipe = agent.Binding
			}
			index := slices.IndexFunc(saved.State.Agents, func(a sdk.AgentCheckpoint) bool { return a.ID == agent.ID })
			if index == -1 {
				saved.State.Agents = append(saved.State.Agents, agent)
			} else {
				agent.Messages = saved.State.Agents[index].Messages
				if agent.Binding == nil {
					agent.Binding = saved.State.Agents[index].Binding
				}
				if agent.DefinitionDigest == "" {
					agent.DefinitionDigest = saved.State.Agents[index].DefinitionDigest
				}
				saved.State.Agents[index] = agent
			}
		}
		for _, agent := range c.CreatedAgents {
			if !options.includesContext(agent.ID) {
				agent.Messages = nil
			}
			saved.State.Agents = append(saved.State.Agents, agent)
		}
		if c.Context != nil {
			index := slices.IndexFunc(saved.State.Agents, func(a sdk.AgentCheckpoint) bool { return a.ID == c.Context.AgentID })
			if index == -1 {
				return fmt.Errorf("session %q has context for an unknown agent", id)
			}
			agent := &saved.State.Agents[index]
			if c.Context.Replace {
				agent.Messages = nil
			}
			if options.includesContext(c.Context.AgentID) {
				agent.Messages = append(agent.Messages, c.Context.Messages...)
			}
		}
		if !all {
			return nil
		}
		if c.Operation != nil {
			if _, ok := saved.Operations[c.Operation.ID]; !ok {
				saved.OperationOrder = append(saved.OperationOrder, c.Operation.ID)
			}
			saved.Operations[c.Operation.ID] = *c.Operation
		}
		if c.Task != nil {
			saved.State.Tasks = replace(saved.State.Tasks, *c.Task, func(v sdk.TaskCheckpoint) bool { return v.Info.ID == c.Task.Info.ID })
		}
		if c.Work != nil {
			saved.State.Work = replace(saved.State.Work, *c.Work, func(v sdk.WorkCheckpoint) bool { return v.Info.ID == c.Work.Info.ID })
		}
		return nil
	})
	if err != nil {
		return Saved{}, err
	}
	return saved, nil
}

func replace[T any](values []T, value T, matches func(T) bool) []T {
	if i := slices.IndexFunc(values, matches); i >= 0 {
		values[i] = value
		return values
	}
	return append(values, value)
}

// OperationInterrupted marks a message that a previous process admitted but
// never applied. The SDK does not recover pending input; Interrupt records it.
const OperationInterrupted sdk.OperationStatus = "interrupted"

// Interrupt marks work left by a previous process as terminal and returns the
// changes a restoring host must persist before starting a runtime.
func (s *Saved) Interrupt() []sdk.Checkpoint {
	var changes []sdk.Checkpoint
	for _, id := range s.OperationOrder {
		op := s.Operations[id]
		if op.Status == sdk.OperationPending {
			op.Status = OperationInterrupted
			s.Operations[id] = op
			changes = append(changes, sdk.Checkpoint{SessionID: s.ID, Operation: &op})
		}
	}
	for i, task := range s.State.Tasks {
		if task.Info.Status == work.Running {
			task.Info.Status = work.Interrupted
			task.Error = "execution interrupted"
			s.State.Tasks[i] = task
			changes = append(changes, sdk.Checkpoint{SessionID: s.ID, Task: &task})
		}
	}
	for i, item := range s.State.Work {
		if item.Info.Status == work.Running {
			item.Info.Status, item.Error = work.Interrupted, "execution interrupted"
			s.State.Work[i] = item
			changes = append(changes, sdk.Checkpoint{SessionID: s.ID, Work: &item})
		}
	}
	for i, agent := range s.State.Agents {
		if agent.ActiveTaskID == "" && agent.Status != sdk.AgentRunning {
			continue
		}
		agent.ActiveTaskID = ""
		if agent.Status == sdk.AgentRunning {
			agent.Status = sdk.AgentIdle
		}
		s.State.Agents[i] = agent
		agent.Messages = nil
		changes = append(changes, sdk.Checkpoint{SessionID: s.ID, Agent: &agent})
	}
	return changes
}

func (s *Store) readContext(ctx context.Context, sessionID, agentID string) ([]sdk.CheckpointMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	saved, err := s.replay(ctx, sessionID, replayOptions{contextAgent: agentID})
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	for _, agent := range saved.State.Agents {
		if agent.ID == agentID {
			return agent.Messages, nil
		}
	}
	return nil, fmt.Errorf("agent %q has no committed history", agentID)
}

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
			if task != nil && task.Info.Status == work.Running && !seenTask[task.Info.ID] {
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
