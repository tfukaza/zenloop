package runs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	agentrecipe "github.com/tfukaza/zenloop/code/recipe"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/code/api"
	"github.com/tfukaza/zenloop/code/internal/sessionstate"
	"github.com/tfukaza/zenloop/code/toolcontainer"
	codeyaml "github.com/tfukaza/zenloop/code/yaml"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/tool"
)

// ModelRuns holds a process's approved targets and caller-owned executions.
type ModelRuns struct {
	ctx     context.Context
	cfg     codeyaml.SessionConfig
	options codeyaml.OpenOptions
	store   *sessionstate.Store
	grants  map[code.ModelRunRole][]string
	targets map[string]*codeyaml.PreparedRun
	host    func(*Execution, context.CancelCauseFunc) error
	settled func(string, error)
	notify  func(string)

	mu     sync.Mutex
	calls  map[api.RunCaller]*modelRun
	active map[*sdk.Session]*modelRun
}

type modelRun struct {
	fingerprint     string
	caller          api.RunCaller
	ready, done     chan struct{}
	cancel          context.CancelCauseFunc
	initial         api.Run
	activeExecution atomic.Pointer[execution]
	result          api.Run
	err             error
	closeErr        error
}

// NewModelRuns snapshots approved YAML before any agent can execute.
func NewModelRuns(ctx context.Context, cfg codeyaml.SessionConfig, options codeyaml.OpenOptions, store *sessionstate.Store, host func(*Execution, context.CancelCauseFunc) error, settled func(string, error), notify func(string)) (*ModelRuns, error) {
	grants, targets, err := codeyaml.LoadModelRuns(ctx, cfg)
	if err != nil {
		return nil, err
	}
	cfg.RootOverrides, cfg.Model, cfg.ModelRuns = agentrecipe.AgentConfigUpdate{}, nil, nil
	return &ModelRuns{
		ctx: ctx, cfg: cfg, options: codeyaml.OpenOptions{OpenMCP: options.OpenMCP, ToolContainer: options.ToolContainer}, store: store,
		grants: grants, targets: targets, host: host, settled: settled, notify: notify,
		calls: make(map[api.RunCaller]*modelRun), active: make(map[*sdk.Session]*modelRun),
	}, nil
}

// Tools returns the model tool bindings for sessions owned by this service.
func (m *ModelRuns) Tools() *code.ModelRunTools {
	var inputs []string
	for _, target := range m.targets {
		inputs = append(inputs, target.DefinitionInputs()...)
	}
	slices.Sort(inputs)
	return &code.ModelRunTools{DefinitionInputs: slices.Compact(inputs), Targets: func(role code.ModelRunRole) []string { return slices.Clone(m.grants[role]) }, Execute: m.execute}
}

// Recover retains the identity of an already settled journaled call.
func (m *ModelRuns) Recover(run api.Run, fingerprint string) {
	if run.Caller == nil {
		return
	}
	item := &modelRun{caller: *run.Caller, fingerprint: fingerprint, initial: api.Run{ID: run.ID}, ready: make(chan struct{}), done: make(chan struct{})}
	close(item.ready)
	close(item.done)
	m.calls[item.caller] = item
}

// RecoverSaved settles pending saved runs before a standalone caller resumes.
func (m *ModelRuns) RecoverSaved(ctx context.Context) error {
	ids, err := m.store.IDs()
	if err != nil {
		return err
	}
	for _, id := range ids {
		run, _, fingerprint, err := m.store.RecoverRun(ctx, id)
		if err != nil {
			return err
		}
		m.Recover(run, fingerprint)
	}
	return nil
}

// Join waits for active executions after the process context is canceled.
func (m *ModelRuns) Join() {
	m.mu.Lock()
	active := slices.Collect(maps.Values(m.active))
	m.mu.Unlock()
	for _, item := range active {
		<-item.done
	}
}

// JoinCaller cancels and joins a closed caller's active run.
func (m *ModelRuns) JoinCaller(root *sdk.Session) error {
	m.mu.Lock()
	item := m.active[root]
	m.mu.Unlock()
	if item == nil {
		return nil
	}
	item.cancel(context.Canceled)
	<-item.done
	return item.closeErr
}

func (m *ModelRuns) execute(ctx tool.Context, agent *sdk.Session, role code.ModelRunRole, name string, raw json.RawMessage) (tool.Result, error) {
	if len(m.grants[role]) == 0 {
		return tool.Result{}, fmt.Errorf("model runs are unavailable for this agent")
	}
	if len(raw) > 4<<20 {
		return tool.Result{}, fmt.Errorf("run tool arguments exceed 4 MiB")
	}
	if name == "run_status" {
		return m.status(ctx, agent, raw)
	}
	var args struct {
		Team       string                     `json:"team"`
		Workflow   string                     `json:"workflow"`
		Assignment string                     `json:"assignment"`
		Inputs     map[string]json.RawMessage `json:"inputs"`
		Background bool                       `json:"background"`
	}
	if err := tool.DecodeArguments(raw, &args); err != nil {
		return tool.Result{}, err
	}
	input := api.RunRequest{Team: args.Team, Workflow: args.Workflow, Assignment: args.Assignment}
	if len(args.Inputs) != 0 {
		input.Inputs = make(map[string]any, len(args.Inputs))
		for name, value := range args.Inputs {
			input.Inputs[name] = value
		}
	}
	request, fingerprint, err := Request(input)
	if err != nil {
		return tool.Result{}, err
	}
	target := "team:" + request.Team
	if request.Workflow != "" {
		target = "workflow:" + request.Workflow
	}
	if !slices.Contains(m.grants[role], target) {
		return tool.Result{}, fmt.Errorf("target %q is not approved for this agent", target)
	}
	if ctx.CallID == "" {
		return tool.Result{}, fmt.Errorf("run requires a tool call identity")
	}
	item, err := m.admit(ctx, agent, ctx.CallID, target, request, fingerprint)
	if err != nil {
		return tool.Result{}, err
	}
	run, err := m.read(ctx, item, !args.Background)
	if err != nil {
		return tool.Result{}, err
	}
	return modelRunResult(modelProjection(run))
}

func (m *ModelRuns) admit(ctx context.Context, agent *sdk.Session, callID, target string, request api.RunRequest, fingerprint string) (*modelRun, error) {
	root := agent.Root()
	caller := api.RunCaller{SessionID: root.ID(), AgentID: agent.ID(), CallID: callID}
	m.mu.Lock()
	if item := m.calls[caller]; item != nil {
		m.mu.Unlock()
		if item.fingerprint != fingerprint {
			return nil, fmt.Errorf("tool call already admitted a different run")
		}
		return item, nil
	}
	if err := ctx.Err(); err != nil {
		m.mu.Unlock()
		return nil, err
	}
	if root.Closed() || agent.Closed() || m.ctx.Err() != nil {
		m.mu.Unlock()
		return nil, sdk.ErrSessionClosed
	}
	if m.active[root] != nil {
		m.mu.Unlock()
		return nil, fmt.Errorf("caller session already has an active model run")
	}
	runCtx, cancel := context.WithCancelCause(m.ctx)
	item := &modelRun{caller: caller, fingerprint: fingerprint, ready: make(chan struct{}), done: make(chan struct{}), cancel: cancel}
	m.calls[caller], m.active[root] = item, item
	options := m.options
	if options.ToolContainer != nil {
		options.Scope = toolcontainer.FromContext(ctx)
		if options.Scope == nil {
			delete(m.calls, caller)
			delete(m.active, root)
			m.mu.Unlock()
			cancel(nil)
			return nil, fmt.Errorf("offline caller has no live tool scope")
		}
		options.ScopeOwner = root.ID()
	}
	m.mu.Unlock()
	go m.run(runCtx, root, item, target, request, options)
	return item, nil
}

func (m *ModelRuns) run(ctx context.Context, root *sdk.Session, item *modelRun, target string, request api.RunRequest, options codeyaml.OpenOptions) {
	defer item.cancel(nil)
	go func() {
		select {
		case <-root.Done():
			item.cancel(context.Canceled)
		case <-ctx.Done():
		}
	}()
	options.PreparedRun = m.targets[target]
	execution, err := open(ctx, m.ctx, m.cfg, options, m.store, request, "", item.fingerprint, &item.caller, m.notify)
	if err == nil {
		item.initial = execution.inner.state
		if m.store != nil {
			item.initial = api.Run{ID: item.initial.ID}
		} else {
			item.activeExecution.Store(execution.inner)
		}
		if m.host != nil {
			err = m.host(execution, item.cancel)
		}
	}
	if err != nil {
		if execution != nil {
			var commitErr error
			item.result, commitErr = execution.InterruptAdmission()
			if m.settled != nil {
				m.settled(item.initial.ID, commitErr)
			}
			item.closeErr = commitErr
			err = errors.Join(err, commitErr)
		}
		item.err = err
		m.mu.Lock()
		delete(m.active, root)
		if execution == nil {
			delete(m.calls, item.caller)
		}
		close(item.done)
		close(item.ready)
		m.mu.Unlock()
		return
	}
	close(item.ready)
	item.result, item.err = execution.Run(ctx)
	if m.host == nil {
		item.err = errors.Join(item.err, execution.Session.Close(context.WithoutCancel(ctx)), execution.CloseResources())
	}
	item.closeErr = item.err
	if m.store != nil {
		item.result = api.Run{}
	}
	if m.settled != nil {
		m.settled(item.initial.ID, item.err)
	}
	m.mu.Lock()
	delete(m.active, root)
	item.activeExecution.Store(nil)
	close(item.done)
	m.mu.Unlock()
}

func (m *ModelRuns) read(ctx context.Context, item *modelRun, wait bool) (api.Run, error) {
	select {
	case <-ctx.Done():
		return api.Run{}, ctx.Err()
	case <-item.ready:
	}
	if wait {
		select {
		case <-ctx.Done():
			return api.Run{}, ctx.Err()
		case <-item.done:
		}
	}
	select {
	case <-item.done:
		if item.err != nil || m.store == nil {
			return item.result, item.err
		}
		return Read(ctx, m.store, item.initial.ID)
	default:
		if m.store != nil {
			return Read(ctx, m.store, item.initial.ID)
		}
		current := item.activeExecution.Load()
		if current == nil {
			<-item.done
			return item.result, item.err
		}
		snapshot := item.initial
		current.mu.Lock()
		snapshot.Steps = slices.Clone(current.state.Steps)
		current.mu.Unlock()
		return snapshot, nil
	}
}

func (m *ModelRuns) status(ctx context.Context, agent *sdk.Session, raw json.RawMessage) (tool.Result, error) {
	var args struct {
		RunID string `json:"run_id"`
		Wait  bool   `json:"wait"`
	}
	if err := tool.DecodeArguments(raw, &args); err != nil {
		return tool.Result{}, err
	}
	if args.Wait && args.RunID == "" {
		return tool.Result{}, fmt.Errorf("wait requires a run ID")
	}
	m.mu.Lock()
	items := slices.Collect(maps.Values(m.calls))
	m.mu.Unlock()
	runs := make([]modelRunResultView, 0)
	for _, item := range items {
		if item.caller.AgentID != agent.ID() || item.caller.SessionID != agent.Root().ID() {
			continue
		}
		select {
		case <-item.ready:
		default:
			continue
		}
		if args.RunID != "" && args.RunID != item.initial.ID {
			continue
		}
		run, err := m.read(ctx, item, args.Wait)
		if err != nil {
			if args.RunID != "" {
				return tool.Result{}, err
			}
			continue
		}
		if args.RunID != "" {
			return modelRunResult(modelProjection(run))
		}
		runs = append(runs, modelRunResultView{ID: run.ID, Status: run.Status})
	}
	if args.RunID != "" {
		return tool.Result{}, fmt.Errorf("unknown run")
	}
	slices.SortFunc(runs, func(a, b modelRunResultView) int { return strings.Compare(a.ID, b.ID) })
	return modelRunResult(map[string]any{"runs": runs})
}

type modelRunStepView struct {
	Path   string        `json:"path"`
	Status api.RunStatus `json:"status"`
}

type modelRunResultView struct {
	ID     string             `json:"run_id"`
	Status api.RunStatus      `json:"status"`
	Text   string             `json:"text,omitempty"`
	Output json.RawMessage    `json:"output,omitempty"`
	Error  string             `json:"error,omitempty"`
	Steps  []modelRunStepView `json:"steps,omitempty"`
}

func modelProjection(run api.Run) modelRunResultView {
	view := modelRunResultView{ID: run.ID, Status: run.Status, Text: run.Text, Output: run.Output, Error: run.Error}
	for _, step := range run.Steps {
		view.Steps = append(view.Steps, modelRunStepView{Path: step.Path, Status: step.Status})
	}
	return view
}

func modelRunResult(value any) (tool.Result, error) {
	raw, err := json.Marshal(value)
	return tool.Result{Data: raw}, err
}
