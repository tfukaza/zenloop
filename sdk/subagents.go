package sdk

import (
	"context"
	"fmt"
	"github.com/tfukaza/zenloop/sdk/tracing"
	"os"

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
	if a.active != nil || a.scheduling || a.editing != nil {
		a.mu.Unlock()
		s.mu.Unlock()
		return nil, ErrBusy
	}
	d := a.preparedDefinition
	if !d.selected.Tools["spawn_agent"] {
		a.mu.Unlock()
		s.mu.Unlock()
		return nil, fmt.Errorf("spawn_agent is disabled")
	}
	definitions := make([]*preparedDefinition, len(requests))
	for i, request := range requests {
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
		children = append(children, child)
		if err = child.initializeResources(childCtx); err != nil {
			break
		}
		child.id, err = s.NewID(childCtx, agentIDPrefix(definition.name))
		if err != nil {
			break
		}
		child.ctx, child.span = s.tracing.StartSpan(child.ctx, tracing.Operation{Name: child.id, Kind: tracing.KindSession, Attributes: map[string]string{"parent_id": a.id}})
		if err = child.openTranscript(s.transcriptDir); err != nil {
			break
		}
		if s.broker != nil {
			child.inbox, err = s.broker.Register(childCtx, child.id)
			if err != nil {
				break
			}
		}
	}
	s.mu.Lock()
	a.mu.Lock()
	a.scheduling = false
	s.initializing -= len(requests)
	if err == nil && (s.closed || a.closed || a.ctx.Err() != nil) {
		err = ErrSessionClosed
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
			child.span.End(tracing.Result{Outcome: "error"})
			child.cancel()
			if child.inbox != nil {
				_ = s.broker.Unregister(context.Background(), child.id)
			}
			_ = child.closeTranscript()
			if child.transcript != nil {
				_ = os.Remove(child.transcript.path)
			}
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
	initializationCtx := a.ctx
	if parentCtx != nil {
		initializationCtx = parentCtx
	}
	childCtx, childCancel := context.WithCancel(a.ctx)
	child := &Session{preparedDefinition: definition, session: s, parentID: a.id, ctx: childCtx, cancel: childCancel}

	published := false
	defer func() {
		if published {
			return
		}
		if child.inbox != nil {
			_ = s.broker.Unregister(context.Background(), child.id)
		}
		_ = child.closeTranscript()
		if child.transcript != nil {
			_ = os.Remove(child.transcript.path)
		}
		child.span.End(tracing.Result{Outcome: "error"})
		childCancel()
		s.signal()
	}()
	initializationErr := child.initializeResources(initializationCtx)
	childID, err := "", initializationErr
	if err == nil {
		childID, err = s.NewID(initializationCtx, agentIDPrefix(definition.name))
	}
	var taskID string
	if err == nil {
		taskID, err = s.NewID(initializationCtx, "task")
	}
	child.id = childID
	if err == nil {
		child.ctx, child.span = s.tracing.StartSpan(child.ctx, tracing.Operation{Name: child.id, Kind: tracing.KindSession, Attributes: map[string]string{"parent_id": a.id}})
	}
	if err == nil {
		err = child.openTranscript(s.transcriptDir)
	}
	if err == nil && s.broker != nil {
		child.inbox, err = s.broker.Register(initializationCtx, child.id)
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
	child.pending = append(child.pending, pendingOperation{operation: Operation{Message: &instruction, Urgency: messaging.Urgent}, handle: &OperationHandle{done: make(chan struct{})}, bytes: len(instruction)})
	child.pendingBytes = len(instruction)
	child.mu.Lock()
	task, err := s.startTaskLocked(child, parentCtx, origin, taskID)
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
