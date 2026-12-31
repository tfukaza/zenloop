package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/tfukaza/zenloop/sdk"
)

// Status is the state of workflow work: a step reported through Progress, or
// any finished work that Outcome classifies, such as a whole run.
type Status string

const (
	// Running is a step's status from its start until it finishes.
	Running Status = "running"
	// Succeeded means the work finished without an error.
	Succeeded Status = "succeeded"
	// Unsuccessful means a repeat reached its limit before its condition held.
	Unsuccessful Status = "unsuccessful"
	// Failed means the work returned any other error.
	Failed Status = "failed"
	// Canceled means the work's context was done when it finished.
	Canceled Status = "canceled"
)

// Progress supplies one step's latest state to the host.
type Progress struct {
	Path     string
	Status   Status
	AgentIDs []string
	Result   json.RawMessage
	Error    string
}

// Runner executes workflows or assignments against one host-owned session.
type Runner struct {
	session      *sdk.Session
	observe      func(Progress) error
	mu           sync.Mutex
	admit        sync.Mutex
	retained     map[string]*sdk.Session
	program      *Program
	decodeOutput bool
}

// NewRunner creates a runner. The observer runs synchronously, serially, and can
// stop execution by returning an error. After task admission, a recording
// failure cancels and settles the affected assignment subtree. A runner is
// used for one run.
func NewRunner(session *sdk.Session, observe func(Progress) error) *Runner {
	return &Runner{session: session, observe: observe, retained: map[string]*sdk.Session{}}
}

// Run executes a resolved workflow.
func (e *Runner) Run(ctx context.Context, program *Program, inputs Values) (Values, error) {
	if ctx == nil {
		return nil, errors.New("workflow context is required")
	}
	if err := program.Validate(); err != nil {
		return nil, err
	}
	if e.session == nil {
		return nil, errors.New("workflow session is required")
	}
	e.program = program
	e.decodeOutput = true
	return e.workflow(ctx, "", program.Targets[program.Root].Workflow, inputs)
}

// Assign runs a direct agent or team assignment.
func (e *Runner) Assign(ctx context.Context, target RunTarget, prompt string, progress *Progress) (Values, error) {
	if ctx == nil || e.session == nil || progress == nil {
		return nil, errors.New("assignment requires a context, session, and progress value")
	}
	return e.assignment(ctx, target, "", "", prompt, progress)
}

func (e *Runner) recordStep(step Progress) error {
	if e.observe == nil {
		return nil
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	step.AgentIDs = slices.Clone(step.AgentIDs)
	step.Result = slices.Clone(step.Result)
	return e.observe(step)
}

// Outcome classifies finished work and returns its status with a message for
// the host. A done context reports Canceled whatever err holds, a nil err
// reports Succeeded, and an err wrapping ErrExhausted reports Unsuccessful.
func Outcome(ctx context.Context, err error) (Status, string) {
	if ctx.Err() != nil {
		return Canceled, ctx.Err().Error()
	}
	if err == nil {
		return Succeeded, ""
	}
	if errors.Is(err, ErrExhausted) {
		return Unsuccessful, err.Error()
	}
	return Failed, err.Error()
}

// ErrExhausted reports a repeat that reached its limit before its condition held.
var ErrExhausted = errors.New("repeat iteration limit exhausted")

// Values holds named workflow inputs, step results, and outputs.
type Values map[string]any

type bindings struct {
	inputs   Values
	steps    Values
	previous Values
}

func (b bindings) lookup(ref string) (any, error) {
	var value any = map[string]any{"inputs": b.inputs, "steps": b.steps, "previous": b.previous}
	for _, key := range strings.Split(ref, ".") {
		object, ok := value.(map[string]any)
		if !ok {
			if named, ok := value.(Values); ok {
				object = named
			}
		}
		v, found := object[key]
		if !found {
			return nil, fmt.Errorf("binding %q has no value", ref)
		}
		value = v
	}
	return value, nil
}

func (b bindings) selectValues(selectors map[string]string, omitPrevious bool) (Values, error) {
	out := Values{}
	for key, ref := range selectors {
		if omitPrevious && b.previous == nil && strings.HasPrefix(ref, "previous.") {
			continue
		}
		value, err := b.lookup(ref)
		if err != nil {
			return nil, err
		}
		out[key] = value
	}
	return out, nil
}

func (b bindings) matches(c Condition) (bool, error) {
	if c.Value != "" {
		value, err := b.lookup(c.Value)
		if err != nil {
			return false, err
		}
		a, err := json.Marshal(value)
		if err != nil {
			return false, err
		}
		expected, err := json.Marshal(c.Equals)
		return string(a) == string(expected), err
	}
	group, all := c.All, c.All != nil
	if !all {
		group = c.Any
	}
	for _, item := range group {
		match, err := b.matches(item)
		if err != nil || match != all {
			return match, err
		}
	}
	return all, nil
}

// NormalizeInputs validates supplied values and applies workflow defaults.
func NormalizeInputs(flow *Workflow, supplied Values) (Values, error) {
	if err := validateInputNames(flow.Inputs, supplied); err != nil {
		return nil, err
	}
	input := maps.Clone(supplied)
	if input == nil {
		input = Values{}
	}
	for name, fallback := range flow.Inputs {
		if _, ok := input[name]; !ok {
			input[name] = fallback
		}
	}
	if _, err := json.Marshal(input); err != nil {
		return nil, fmt.Errorf("workflow inputs: %w", err)
	}
	return input, nil
}

func (e *Runner) workflow(ctx context.Context, path string, flow *Workflow, input Values) (Values, error) {
	input, err := NormalizeInputs(flow, input)
	if err != nil {
		return nil, err
	}
	b := bindings{inputs: input, steps: Values{}}
	result, err := e.sequence(ctx, path, path, flow.Steps, b)
	if err != nil {
		return nil, err
	}
	b.steps = result
	return b.selectValues(flow.Output, false)
}

func (e *Runner) sequence(ctx context.Context, path, scope string, steps []Step, b bindings) (Values, error) {
	b.steps = maps.Clone(b.steps)
	out := Values{}
	for _, step := range steps {
		result, err := e.step(ctx, path+"/"+step.Name, scope, step, b)
		if err != nil {
			return out, err
		}
		b.steps[step.Name], out[step.Name] = result, result
	}
	return out, nil
}

func (e *Runner) parallel(ctx context.Context, path, scope string, steps []Step, b bindings) (Values, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type branch struct {
		name   string
		output Values
		err    error
	}
	results := make(chan branch, len(steps))
	for _, step := range steps {
		go func() {
			output, err := e.step(ctx, path+"/"+step.Name, scope, step, b)
			results <- branch{step.Name, output, err}
		}()
	}
	out := Values{}
	var first error
	for range steps {
		result := <-results
		if result.err == nil {
			out[result.name] = result.output
		} else if first == nil {
			first = result.err
			cancel()
		}
	}
	return out, first
}

func (e *Runner) step(ctx context.Context, path, scope string, step Step, b bindings) (Values, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	state := Progress{Path: path, Status: Running}
	if err := e.recordStep(state); err != nil {
		return nil, err
	}
	output, err := e.evaluate(ctx, path, scope, step, b, &state)
	if output != nil {
		var marshalErr error
		state.Result, marshalErr = json.Marshal(output)
		err = errors.Join(err, marshalErr)
	}
	state.Status, state.Error = Outcome(ctx, err)
	if saveErr := e.recordStep(state); saveErr != nil {
		return output, fmt.Errorf("record step %s: %w", path, saveErr)
	}
	if err != nil {
		return output, fmt.Errorf("%s: %w", path, err)
	}
	return output, nil
}

func (e *Runner) evaluate(ctx context.Context, path, scope string, step Step, b bindings, state *Progress) (Values, error) {
	switch {
	case step.Invoke != nil:
		call := step.Invoke
		input, err := b.selectValues(call.Inputs, true)
		if err != nil {
			return nil, err
		}
		target := e.program.Targets[call.Definition]
		if target.Workflow != nil {
			out, err := e.workflow(ctx, path, target.Workflow, input)
			return Values{"output": out}, err
		}
		prompt, err := AssignmentText(call.Instruction, input)
		if err != nil {
			return nil, err
		}
		return e.assignment(ctx, target, scope, call.Reuse, prompt, state)
	case step.Sequence != nil:
		out, err := e.sequence(ctx, path, scope, step.Sequence, b)
		return Values{"steps": out}, err
	case step.Parallel != nil:
		out, err := e.parallel(ctx, path, scope, step.Parallel, b)
		return Values{"steps": out}, err
	case step.If != nil:
		match, err := b.matches(step.If.Condition)
		if err != nil {
			return nil, err
		}
		branch := step.If.Else
		if match {
			branch = step.If.Then
		}
		out, err := e.sequence(ctx, path, scope, branch, b)
		return Values{"steps": out}, err
	default:
		return e.repeat(ctx, path, scope, step.Repeat, b)
	}
}

func (e *Runner) repeat(ctx context.Context, path, scope string, repeat *Repeat, b bindings) (Values, error) {
	b.previous = nil
	var out Values
	for iteration := 1; iteration <= repeat.Limit; iteration++ {
		var err error
		out, err = e.sequence(ctx, fmt.Sprintf("%s/%d", path, iteration), scope, repeat.Steps, b)
		if err != nil {
			return Values{"steps": out}, err
		}
		check := b
		check.steps = maps.Clone(b.steps)
		maps.Copy(check.steps, out)
		ok, err := check.matches(repeat.Until)
		if err != nil || ok {
			return Values{"steps": out}, err
		}
		b.previous = out
	}
	return Values{"steps": out}, ErrExhausted
}

type assignmentResult struct {
	agentID string
	result  sdk.SessionResult
	err     error
}

func (e *Runner) assignment(ctx context.Context, target RunTarget, scope, slot, prompt string, state *Progress) (Values, error) {
	agent, members, done, unsubscribe, err := e.admitAssignment(ctx, target, scope, slot, prompt, state)
	if err != nil {
		return nil, err
	}
	defer unsubscribe()
	if len(members) != 0 {
		if err := StartTeam(ctx, agent, members, prompt); err != nil {
			for _, member := range members {
				err = errors.Join(err, member.Delete(context.WithoutCancel(ctx)))
			}
			return nil, err
		}
	}
	var output Values
	var first error
	for range cap(done) {
		var item assignmentResult
		select {
		case item = <-done:
		case <-ctx.Done():
			first = errors.Join(first, ctx.Err())
			agent.Cancel()
			_ = agent.WaitIdle(context.WithoutCancel(ctx))
			return nil, first
		}
		if item.err != nil && first == nil {
			first = item.err
			if item.agentID != agent.ID() {
				first = fmt.Errorf("required team member %s: %w", item.agentID, item.err)
			}
			agent.Cancel()
		}
		if item.agentID == agent.ID() && item.err == nil {
			output = Values{"text": item.result.Text}
			if item.result.Output != nil {
				output["output"] = item.result.Output
			}
		}
	}
	if first == nil {
		first = agent.WaitIdle(ctx)
	}
	if ctx.Err() != nil {
		agent.Cancel()
		_ = agent.WaitIdle(context.WithoutCancel(ctx))
	} else if first != nil {
		_ = agent.WaitIdle(context.WithoutCancel(ctx))
	}
	if output != nil {
		if raw, ok := output["output"].(json.RawMessage); ok && e.decodeOutput {
			var data any
			decoder := json.NewDecoder(bytes.NewReader(raw))
			decoder.UseNumber()
			if err := decoder.Decode(&data); err != nil {
				return nil, err
			}
			output["output"] = data
		}
	}
	return output, first
}

func (e *Runner) admitAssignment(ctx context.Context, target RunTarget, scope, slot, prompt string, state *Progress) (_ *sdk.Session, _ []*sdk.Session, _ chan assignmentResult, _ func(), err error) {
	e.admit.Lock()
	defer e.admit.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, nil, nil, nil, err
	}
	agent := e.session
	var children []*sdk.Session
	var created *sdk.Session
	var key string
	defer func() {
		if err == nil {
			return
		}
		cleanup := context.WithoutCancel(ctx)
		if created != nil {
			if slot != "" {
				delete(e.retained, key)
			}
			err = errors.Join(err, created.Delete(cleanup))
			return
		}
		for _, child := range children {
			err = errors.Join(err, child.Delete(cleanup))
		}
	}()
	if target.Agent != "" {
		key = scope + ":" + slot
		agent = e.retained[key]
		if slot == "" || agent == nil {
			prepared, err := prepareChildren(ctx, e.session, sdk.SpawnRequest{Name: target.Agent})
			if err != nil {
				return nil, nil, nil, nil, err
			}
			agent = prepared[0]
			created = agent
			if slot != "" {
				e.retained[key] = agent
			}
		}
	}
	if len(target.Members) > 0 {
		members := append([]sdk.SpawnRequest(nil), target.Members...)
		for i := range members {
			members[i].RecordOnly = true
			members[i].Instruction += "\n\nTeam assignment:\n" + prompt
		}
		var err error
		children, err = prepareChildren(ctx, agent, members...)
		if err != nil {
			return nil, nil, nil, nil, err
		}
	}
	state.AgentIDs = append(state.AgentIDs, agent.ID())
	for _, child := range children {
		state.AgentIDs = append(state.AgentIDs, child.ID())
	}
	if err := e.recordStep(*state); err != nil {
		return nil, nil, nil, nil, err
	}
	members := append([]*sdk.Session{agent}, children...)
	results := make(chan assignmentResult, len(members))
	var unsubscribers []func()
	unsubscribe := func() {
		for _, stop := range unsubscribers {
			stop()
		}
	}
	for _, member := range members {
		read := sync.Once{}
		stop, err := member.RegisterCallbacks(sdk.SessionCallbacks{AfterTask: []sdk.AfterTaskCallback{func(outcome sdk.TaskResultContext) {
			if outcome.Agent.ID == member.ID() {
				read.Do(func() {
					results <- assignmentResult{member.ID(), outcome.Result, outcome.Err}
				})
			}
		}}})
		if err != nil {
			unsubscribe()
			return nil, nil, nil, nil, err
		}
		unsubscribers = append(unsubscribers, stop)
	}
	if len(children) == 0 {
		if err := agent.Start(prompt); err != nil {
			unsubscribe()
			return nil, nil, nil, nil, err
		}
	}
	return agent, children, results, unsubscribe, nil
}

// Results from a previous step may briefly reserve this parent for delivery.
func prepareChildren(ctx context.Context, parent *sdk.Session, requests ...sdk.SpawnRequest) ([]*sdk.Session, error) {
	changes, err := parent.Observe(ctx)
	if err != nil {
		return nil, err
	}
	defer changes.Close()
	for {
		children, err := parent.PrepareChildren(requests...)
		if !errors.Is(err, sdk.ErrBusy) {
			return children, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case _, open := <-changes.Changed:
			if !open {
				return nil, sdk.ErrSessionClosed
			}
		}
	}
}

// AssignmentText combines an instruction and structured inputs.
func AssignmentText(prompt string, inputs Values) (string, error) {
	if len(inputs) == 0 {
		return prompt, nil
	}
	raw, err := json.Marshal(inputs)
	if err != nil {
		return "", fmt.Errorf("assignment inputs: %w", err)
	}
	if prompt != "" {
		prompt += "\n\n"
	}
	return prompt + "Inputs:\n" + string(raw), nil
}
