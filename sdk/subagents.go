package sdk

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/tfukaza/zenloop/sdk/tracing"
	"maps"
	"os"
	"strings"

	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/work"
)

// SpawnOptions selects the lifetime of the child's initial task.
type SpawnOptions struct{ Lifetime work.Lifetime }

// SpawnRequest selects a declared child recipe and stores its initial assignment.
type SpawnRequest struct {
	Name        string
	Instruction string
}

// Spawn prepares independent child conversations without starting model work.
// It snapshots the named recipes and stores each initial instruction. Start on
// this session later starts prepared descendants. Results preserve request order;
// invalid requests and initialization failures publish no partial child batch.
// The parent must be idle, healthy, and open; empty batches are invalid.
func (a *Session) Spawn(requests ...SpawnRequest) ([]*Session, error) {
	if len(requests) == 0 {
		return nil, &ConfigError{fmt.Errorf("at least one child is required")}
	}
	return a.prepareChildren(requests, false, false)
}

// PrepareChildren prepares a batch for host supervision without requiring a
// model-facing spawn tool. Subagent capability selection still applies.
func (a *Session) PrepareChildren(requests ...SpawnRequest) ([]*Session, error) {
	if len(requests) == 0 {
		return nil, nil
	}
	return a.prepareChildren(requests, false, true)
}

// Fork prepares an idle child from this agent's current configuration and
// complete conversation. The caller must explicitly start the child.
func (a *Session) Fork() (*Session, error) {
	children, err := a.prepareChildren([]SpawnRequest{{}}, true, false)
	if err != nil {
		return nil, err
	}
	return children[0], nil
}

func (a *Session) prepareChildren(requests []SpawnRequest, fork, host bool) ([]*Session, error) {
	if fork {
		if err := a.wake(a.ctx); err != nil {
			return nil, err
		}
	}
	s := a.session
	s.mu.Lock()
	a.mu.Lock()
	if s.closed || a.closed || a.ctx.Err() != nil {
		a.mu.Unlock()
		s.mu.Unlock()
		return nil, ErrSessionClosed
	}
	if a.failed {
		a.mu.Unlock()
		s.mu.Unlock()
		return nil, ErrAgentFailed
	}
	if (fork && a.sleeping) || a.active != nil || a.scheduling || a.editing != nil {
		a.mu.Unlock()
		s.mu.Unlock()
		return nil, ErrBusy
	}
	d := a.preparedDefinition
	if !host && !fork && !d.selected.Tools["spawn_agent"] {
		a.mu.Unlock()
		s.mu.Unlock()
		return nil, fmt.Errorf("spawn_agent is disabled")
	}
	var history ContextWindow
	var loaded map[string]bool
	var rootBinding bool
	if fork {
		if err := a.history.validate(); err != nil {
			a.mu.Unlock()
			s.mu.Unlock()
			return nil, err
		}
		history = a.history.snapshot()
		loaded = maps.Clone(a.loadedTools)
		rootBinding = a.parentID == "" || a.forkRootBinding
	}
	definitions := make([]*preparedDefinition, len(requests))
	for i, request := range requests {
		if fork {
			definitions[i] = d
			continue
		}
		if len(request.Instruction) > s.limits.MaxBytes {
			a.mu.Unlock()
			s.mu.Unlock()
			return nil, messaging.ErrFull
		}
		for _, candidate := range d.subagents {
			if candidate.name == request.Name {
				definitions[i] = candidate
				break
			}
		}
		if definitions[i] == nil {
			a.mu.Unlock()
			s.mu.Unlock()
			return nil, fmt.Errorf("unknown subagent %q", request.Name)
		}
	}
	a.scheduling = true
	s.initializing += len(requests)
	a.workers.Add(1)
	s.workers.Add(1)
	a.mu.Unlock()
	s.mu.Unlock()
	defer a.workers.Done()
	defer s.workers.Done()
	var children []*Session
	var err error
	for i, definition := range definitions {
		childCtx, cancel := context.WithCancel(a.ctx)
		child := &Session{session: s, preparedDefinition: definition, parentID: a.id, ctx: childCtx, cancel: cancel, initialInstruction: requests[i].Instruction}
		if fork {
			child.initFork(history, loaded, rootBinding)
		}
		children = append(children, child)
		if err = child.initializeChild(childCtx); err != nil {
			break
		}
	}
	s.mu.Lock()
	a.mu.Lock()
	a.scheduling = false
	s.initializing -= len(requests)
	if err == nil && (s.closed || a.closed || a.ctx.Err() != nil) {
		err = ErrSessionClosed
	}
	if err == nil && s.checkpoint != nil {
		created := make([]AgentCheckpoint, 0, len(children))
		for _, child := range children {
			created = append(created, child.creationCheckpointLocked())
		}
		err = s.commitCheckpoint(Checkpoint{CreatedAgents: created})
	}
	if err == nil {
		for _, child := range children {
			s.agents = append(s.agents, child)
			s.agentIndex[child.id] = child
			if child.inbox != nil {
				s.watchInbox(child)
			}
		}
	}
	a.mu.Unlock()
	s.mu.Unlock()
	if err != nil {
		for _, child := range children {
			child.discardChild()
		}
		s.signal()
		return nil, err
	}
	s.signal()
	return children, nil
}

func (a *Session) spawn(d *preparedDefinition, name, instruction string, options SpawnOptions) (*Session, *Task, error) {
	if err := a.checkDeleted(); err != nil {
		return nil, nil, err
	}
	if options.Lifetime < work.SessionLifetime || options.Lifetime > work.TaskLifetime {
		return nil, nil, &ConfigError{fmt.Errorf("invalid child lifetime")}
	}
	var definition *preparedDefinition
	for _, child := range d.subagents {
		if child.name == name {
			definition = child
			break
		}
	}
	if !d.selected.Tools["spawn_agent"] {
		return nil, nil, fmt.Errorf("spawn_agent is disabled")
	}
	if definition == nil {
		return nil, nil, fmt.Errorf("unknown subagent %q", name)
	}
	return a.startChild(a.ctx, definition, instruction, options, "")
}

func (a *Session) startChild(invocation context.Context, definition *preparedDefinition, instruction string, options SpawnOptions, forkCallID string) (*Session, *Task, error) {
	s := a.session
	if len(instruction) > s.limits.MaxBytes {
		return nil, nil, messaging.ErrFull
	}
	s.mu.Lock()
	if err := a.checkDeleted(); err != nil {
		s.mu.Unlock()
		return nil, nil, err
	}
	if s.closed || s.ctx.Err() != nil {
		s.mu.Unlock()
		return nil, nil, ErrSessionClosed
	}
	if s.runningSubagents+s.initializing >= s.workLimits.MaxSubagentTasks {
		s.mu.Unlock()
		return nil, nil, ErrWorkCapacity
	}
	a.mu.Lock()
	parentTask := a.active
	var history ContextWindow
	var loaded map[string]bool
	var rootBinding bool
	if forkCallID != "" {
		if parentTask == nil || !a.isForkCallLocked(forkCallID) {
			a.mu.Unlock()
			s.mu.Unlock()
			return nil, nil, ErrBusy
		}
		definition = a.preparedDefinition
		history = a.history.snapshot()
		history.messages = history.messages[:len(history.messages)-1]
		loaded = maps.Clone(a.loadedTools)
		rootBinding = a.parentID == "" || a.forkRootBinding
	}
	a.mu.Unlock()
	var parentCtx context.Context
	origin := ""
	if parentTask != nil {
		origin = parentTask.id
	}
	if options.Lifetime == work.TaskLifetime {
		if parentTask == nil {
			s.mu.Unlock()
			return nil, nil, fmt.Errorf("task-lifetime child requires an active task")
		}
		parentCtx = parentTask.ctx
	}
	s.initializing++
	s.workers.Add(1)
	a.workers.Add(1)
	s.mu.Unlock()
	defer s.workers.Done()
	defer a.workers.Done()
	initializationCtx := invocation
	if parentCtx != nil {
		initializationCtx = parentCtx
	}
	childCtx, childCancel := context.WithCancel(a.ctx)
	child := &Session{preparedDefinition: definition, session: s, parentID: a.id, ctx: childCtx, cancel: childCancel}

	if forkCallID != "" {
		child.initFork(history, loaded, rootBinding)
	}
	published := false
	defer func() {
		if published {
			return
		}
		child.discardChild()
		s.signal()
	}()
	err := child.initializeChild(initializationCtx)
	var taskID string
	if err == nil {
		taskID, err = s.NewID(initializationCtx, "task")
	}
	s.mu.Lock()
	s.initializing--
	if a.checkDeleted() != nil {
		err = ErrAgentDeleted
	}
	if err == nil && (s.closed || s.ctx.Err() != nil) {
		err = ErrSessionClosed
	}
	if err == nil {
		err = initializationCtx.Err()
	}
	if err != nil {
		s.mu.Unlock()
		return nil, nil, err
	}
	pending := pendingOperation{
		operation: Operation{Message: &instruction, Urgency: messaging.Urgent, Checkpoint: s.checkpoint != nil},
		handle:    &OperationHandle{done: make(chan struct{})}, bytes: len(instruction),
	}
	if pending.operation.Checkpoint {
		pending.handle.id = OperationID(newInternalID())
	}
	child.pending = append(child.pending, pending)
	child.pendingBytes = len(instruction)
	child.mu.Lock()
	task, err := s.startTaskLocked(child, parentCtx, origin, taskID, operationCheckpoint(child.id, pending, taskID, "pending", nil))
	child.mu.Unlock()
	if err != nil {
		s.mu.Unlock()
		return nil, nil, err
	}
	s.agents = append(s.agents, child)
	s.agentIndex[child.id] = child
	published = true
	if child.inbox != nil {
		s.watchInbox(child)
	}
	s.mu.Unlock()
	s.signal()
	return child, task, err
}

func (a *Session) initializeChild(ctx context.Context) error {
	if err := a.initializeResources(ctx); err != nil {
		return err
	}
	id, err := a.session.NewID(ctx, agentIDPrefix(a.name))
	if err != nil {
		return err
	}
	a.id = id
	a.ctx, a.span = a.session.tracing.StartSpan(a.ctx, tracing.Operation{Name: id, Kind: tracing.KindSession, Attributes: map[string]string{"parent_id": a.parentID}})
	if err := a.openTranscript(a.session.transcriptDir); err != nil {
		return err
	}
	if a.session.broker != nil {
		a.inbox, err = a.session.broker.Register(ctx, id)
	}
	return err
}

func (a *Session) discardChild() {
	a.cancel()
	if a.inbox != nil {
		_ = a.session.broker.Unregister(context.Background(), a.id)
	}
	_ = a.closeTranscript()
	if a.transcript != nil {
		_ = os.Remove(a.transcript.path)
	}
	a.span.End(tracing.Result{Outcome: "error"})
}

func (a *Session) spawnTool(d *preparedDefinition) tool.Tool {
	return spawnAgentTool{agent: a, definition: d}
}

const (
	spawnAgentToolName        = "spawn_agent"
	spawnAgentToolDescription = "Start a declared subagent asynchronously."
)

type spawnAgentTool struct {
	agent      *Session
	definition *preparedDefinition
}

type spawnAgentInput struct {
	Name        string `json:"name"`
	Instruction string `json:"instruction"`
}

type spawnAgentOutput struct {
	AgentID string `json:"agent_id"`
	TaskID  string `json:"task_id"`
}

func (t spawnAgentTool) Run(ctx tool.Context, input spawnAgentInput) (*spawnAgentOutput, error) {
	child, task, err := t.agent.spawn(t.definition, input.Name, input.Instruction, SpawnOptions{Lifetime: t.definition.parameters.SubagentLifetime})
	if err != nil {
		return nil, err
	}
	return &spawnAgentOutput{AgentID: child.id, TaskID: task.id}, nil
}

func (t spawnAgentTool) ConfigureDefinition(d *tool.Definition) {
	names := make([]any, 0, len(t.definition.subagents))
	description := "Start a declared subagent asynchronously. Returns agent_id and task_id; completion is delivered automatically. Available agents:"
	for _, child := range t.definition.subagents {
		names = append(names, child.name)
		description += "\n" + child.name + ": " + child.description
	}
	*d = tool.Definition{
		Name: "spawn_agent", Description: description,
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"name":        map[string]any{"type": "string", "enum": names},
				"instruction": map[string]any{"type": "string"},
			},
			"required": []string{"name", "instruction"}, "additionalProperties": false,
		},
		OutputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"agent_id": map[string]any{"type": "string"},
				"task_id":  map[string]any{"type": "string"},
			},
			"required": []string{"agent_id", "task_id"}, "additionalProperties": false,
		},
	}
}

func (a *Session) isForkCallLocked(id string) bool {
	if a.history.tail == nil {
		return false
	}
	for _, call := range a.history.tail.value.Message.ToolCalls().All() {
		if call.ID() == id && call.Name() == "fork_agent" {
			return true
		}
	}
	return false
}

func (a *Session) initFork(history ContextWindow, loaded map[string]bool, rootBinding bool) {
	a.forked, a.forkRootBinding, a.awaitAssignment = true, rootBinding, true
	a.loadedTools = loaded
	for _, message := range history.messages {
		a.history.appendEntry(message)
	}
}

// ForkAgentTool returns the opt-in model tool for asynchronous self-forks.
func ForkAgentTool() tool.Tool { return forkAgentTool{} }

type forkAgentTool struct{ agent *Session }

func (t forkAgentTool) BindAgent(a *Session) tool.Tool {
	t.agent = a
	return t
}
func (forkAgentTool) RequiresForeground() bool { return true }

func (forkAgentTool) Definition() tool.Definition {
	return tool.Definition{
		Name: "fork_agent", Description: "Start a child with a copy of the conversation through the last complete tool boundary.",
		Parameters:   map[string]any{"type": "object", "properties": map[string]any{"instruction": map[string]any{"type": "string"}}, "required": []string{"instruction"}, "additionalProperties": false},
		OutputSchema: map[string]any{"type": "object", "properties": map[string]any{"agent_id": map[string]any{"type": "string"}, "task_id": map[string]any{"type": "string"}}, "required": []string{"agent_id", "task_id"}},
	}
}

func (t forkAgentTool) Execute(ctx tool.Context, raw json.RawMessage) (tool.Result, error) {
	var input struct {
		Instruction string `json:"instruction"`
	}
	if err := tool.DecodeArguments(raw, &input); err != nil {
		return tool.Result{}, err
	}
	if strings.TrimSpace(input.Instruction) == "" {
		return tool.Result{}, fmt.Errorf("fork instruction is required")
	}
	if t.agent == nil || ctx.CallID == "" {
		return tool.Result{}, fmt.Errorf("fork tool requires an agent")
	}
	child, task, err := t.agent.startChild(ctx, nil, input.Instruction, SpawnOptions{Lifetime: work.SessionLifetime}, ctx.CallID)
	if err != nil {
		return tool.Result{}, err
	}
	data, err := json.Marshal(spawnAgentOutput{AgentID: child.ID(), TaskID: task.ID()})
	return tool.Result{Data: data}, err
}
