// Package runs executes Code's declarative definitions independently of the transport.
package runs

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/tfukaza/zenloop/code/api"
	"github.com/tfukaza/zenloop/code/internal/sessionstate"
	codeyaml "github.com/tfukaza/zenloop/code/yaml"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/workflow"
)

// Request normalizes a selection so submission and idempotency use one contract.
func Request(in api.RunRequest) (api.RunRequest, string, error) {
	count := 0
	for _, value := range []string{in.Agent, in.Team, in.Workflow, in.File} {
		if value != "" {
			count++
		}
	}
	if count != 1 {
		return in, "", fmt.Errorf("select exactly one of agent, team, workflow, or file")
	}
	if in.File != "" {
		in.File = filepath.Clean(in.File)
		if !filepath.IsLocal(in.File) {
			return in, "", fmt.Errorf("definition file must be relative to the project")
		}
	}
	in.Assignment = strings.TrimSpace(in.Assignment)
	raw, err := json.Marshal(in)
	if err != nil {
		return in, "", err
	}
	// Copy nested caller-owned input values and canonicalize JSON before hashing.
	if err := json.Unmarshal(raw, &in); err != nil {
		return in, "", err
	}
	raw, err = json.Marshal(in)
	if err != nil {
		return in, "", err
	}
	return in, fmt.Sprintf("%x", sha256.Sum256(raw)), nil
}

// Execution owns one admitted run and its runtime resources.
type Execution struct {
	Session        *sdk.Session
	ScopeOwner     string
	CloseResources func() error
	// JoinClosedCaller settles separately hosted work when assignment failure closes this session.
	JoinClosedCaller func(*sdk.Session) error
	toolLifetime     <-chan struct{}
	inner            *execution
}

type execution struct {
	session *sdk.Session
	program *workflow.Program
	target  workflow.RunTarget
	store   *sessionstate.Store
	notify  func(string)
	state   api.Run
	mu      sync.Mutex
}

// Open validates and admits a run before returning an execution that can start.
func Open(ctx context.Context, cfg codeyaml.SessionConfig, options codeyaml.OpenOptions, store *sessionstate.Store, request api.RunRequest, key, fingerprint string, notify func(string)) (*Execution, error) {
	return open(ctx, ctx, cfg, options, store, request, key, fingerprint, nil, notify)
}

func open(ctx, sessionCtx context.Context, cfg codeyaml.SessionConfig, options codeyaml.OpenOptions, store *sessionstate.Store, request api.RunRequest, key, fingerprint string, caller *api.RunCaller, notify func(string)) (*Execution, error) {
	var program *workflow.Program
	options.Agent, options.Team, options.Workflow, options.File = request.Agent, request.Team, request.Workflow, request.File
	options.Persist, options.Program = store != nil, &program
	setup, recipe, cleanup, err := codeyaml.OpenSession(ctx, cfg, options)
	if err != nil {
		return nil, err
	}
	var snapshot json.RawMessage
	if program == nil {
		if request.Assignment == "" && len(request.Inputs) == 0 {
			return nil, errors.Join(fmt.Errorf("run requires -p or --inputs"), cleanup())
		}
	} else {
		if request.Assignment != "" {
			request.Inputs = maps.Clone(request.Inputs)
			if request.Inputs == nil {
				request.Inputs = map[string]any{}
			}
			if _, exists := request.Inputs["assignment"]; exists {
				return nil, errors.Join(fmt.Errorf("assignment was supplied twice"), cleanup())
			}
			request.Inputs["assignment"] = request.Assignment
		}
		request.Inputs, err = workflow.NormalizeInputs(program.Targets[program.Root].Workflow, request.Inputs)
		if err == nil {
			snapshot, err = json.Marshal(program)
		}
		if err != nil {
			return nil, errors.Join(err, cleanup())
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, errors.Join(err, cleanup())
	}
	state := api.Run{Request: request, Status: api.RunRunning, Caller: caller}
	var session *sdk.Session
	if store != nil {
		session, err = store.CreateRun(sessionCtx, recipe, setup, &sessionstate.RunRecord{Start: &state, Key: key, Fingerprint: fingerprint, Program: snapshot})
	} else {
		session, err = sdk.NewSession(sessionCtx, setup.Root, setup.Config)
	}
	if err != nil {
		return nil, errors.Join(err, cleanup())
	}
	state.ID, state.SessionID = session.ID(), session.ID()
	target := workflow.RunTarget{Members: setup.InitialChildren}
	inner := &execution{session: session, program: program, target: target, store: store, notify: notify, state: state}
	return &Execution{toolLifetime: setup.Config.ToolLifetime, Session: session, ScopeOwner: options.ScopeOwner, CloseResources: cleanup, inner: inner}, nil
}

// InterruptAdmission commits a terminal result when an admitted run cannot be hosted.
func (r *Execution) InterruptAdmission() (api.Run, error) {
	state := r.inner.state
	state.Status, state.Error = api.RunInterrupted, "owner closed before the run started"
	err := r.inner.commit(sessionstate.RunRecord{Status: state.Status, Error: state.Error})
	return state, err
}

// Run executes the admitted program once and commits its terminal outcome.
func (r *Execution) Run(ctx context.Context) (api.Run, error) {
	e := r.inner
	runner := workflow.NewRunner(e.session, func(step workflow.Progress) error {
		return e.recordStep(api.RunStep{Path: step.Path, Status: runStatus(step.Status), AgentIDs: step.AgentIDs, TaskIDs: step.TaskIDs, Result: step.Result, Error: step.Error})
	})
	var output workflow.Values
	var err error
	if e.program != nil {
		output, err = runner.Run(ctx, e.program, e.state.Request.Inputs)
		if err == nil {
			e.state.Output, err = json.Marshal(output)
		}
	} else {
		step := api.RunStep{Path: "/assignment", Status: api.RunRunning}
		progress := workflow.Progress{Path: step.Path, Status: workflow.Running}
		if err = e.recordStep(step); err == nil {
			var prompt string
			prompt, err = workflow.AssignmentText(e.state.Request.Assignment, e.state.Request.Inputs)
			if err == nil {
				output, err = runner.Assign(ctx, e.target, prompt, &progress)
			}
			if output != nil {
				e.state.Text, _ = output["text"].(string)
				e.state.Output, _ = output["output"].(json.RawMessage)
				step.Result, _ = json.Marshal(output)
			}
			step.AgentIDs, step.TaskIDs = progress.AgentIDs, progress.TaskIDs
			step.Status, step.Error = outcome(ctx, err)
			err = errors.Join(err, e.recordStep(step))
		}
	}
	if r.JoinClosedCaller != nil && r.Session.Closed() {
		err = errors.Join(err, r.JoinClosedCaller(r.Session))
	}
	e.state.Status, e.state.Error = outcome(ctx, err)
	select {
	case <-r.toolLifetime:
		e.state.Status, e.state.Error = api.RunInterrupted, "offline tool container stopped"
	default:
	}
	if errors.Is(context.Cause(ctx), ErrInterrupted) {
		e.state.Status, e.state.Error = api.RunInterrupted, "worker stopped before the run settled"
	}
	terminal := sessionstate.RunRecord{Status: e.state.Status, Text: e.state.Text, Output: e.state.Output, Error: e.state.Error}
	if commitErr := e.commit(terminal); commitErr != nil {
		return e.state, commitErr
	}
	return e.state, nil
}

func (e *execution) recordStep(step api.RunStep) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.commit(sessionstate.RunRecord{Step: &step}); err != nil {
		return err
	}
	for i, prior := range e.state.Steps {
		if prior.Path == step.Path {
			e.state.Steps[i] = step
			return nil
		}
	}
	e.state.Steps = append(e.state.Steps, step)
	return nil
}

func (e *execution) commit(record sessionstate.RunRecord) error {
	if e.store != nil {
		if err := e.store.AppendRun(e.state.ID, record); err != nil {
			return err
		}
	}
	if e.notify != nil {
		e.notify(e.state.SessionID)
	}
	return nil
}

// outcome reports finished work in the worker protocol.
func outcome(ctx context.Context, err error) (api.RunStatus, string) {
	status, message := workflow.Outcome(ctx, err)
	return runStatus(status), message
}

// runStatus converts a workflow status to the worker protocol. A status without
// a wire name is reported as failed rather than passed to clients.
func runStatus(status workflow.Status) api.RunStatus {
	switch status {
	case workflow.Running:
		return api.RunRunning
	case workflow.Succeeded:
		return api.RunSucceeded
	case workflow.Unsuccessful:
		return api.RunUnsuccessful
	case workflow.Canceled:
		return api.RunCanceled
	case workflow.Failed:
		return api.RunFailed
	default:
		return api.RunFailed
	}
}

// Read reads the declared run for a session ID.
func Read(ctx context.Context, store *sessionstate.Store, id string) (api.Run, error) {
	run, _, _, err := store.Run(ctx, id)
	if err == nil && run.ID == "" {
		err = os.ErrNotExist
	}
	return run, err
}

// ErrInterrupted identifies execution canceled by worker shutdown.
var ErrInterrupted = errors.New("worker stopped before the run settled")

// List reads run projections in stable ID order. A nil ID list scans the store.
func List(ctx context.Context, store *sessionstate.Store, ids []string) ([]api.Run, error) {
	offline := ids == nil
	if offline {
		var err error
		ids, err = store.IDs()
		if err != nil {
			return nil, err
		}
	}
	slices.Sort(ids)
	out := make([]api.Run, 0, len(ids))
	for _, id := range ids {
		read := store.Run
		if offline {
			read = store.RecoverRun
		}
		run, _, _, err := read(ctx, id)
		if err != nil {
			return nil, err
		}
		if run.ID != "" {
			out = append(out, run)
		}
	}
	return out, nil
}
