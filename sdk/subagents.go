package sdk

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/tfukaza/zenloop/sdk/internal/runtime"
	"github.com/tfukaza/zenloop/sdk/internal/subagents"

	"github.com/tfukaza/zenloop/sdk/internal/identity"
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

// PrepareChildren creates child conversations for host supervision. Each child
// starts independently through Start. Subagent capability selection applies.
func (a *Session) PrepareChildren(requests ...SpawnRequest) ([]*Session, error) {
	if len(requests) == 0 {
		return nil, nil
	}
	return a.prepareChildren(requests, false)
}

// Fork prepares an idle child from this agent's current configuration and
// complete conversation. The caller must explicitly start the child.
func (a *Session) Fork() (*Session, error) {
	children, err := a.prepareChildren([]SpawnRequest{{}}, true)
	if err != nil {
		return nil, err
	}
	return children[0], nil
}

func (a *Session) prepareChildren(requests []SpawnRequest, fork bool) ([]*Session, error) {
	if fork {
		if err := a.wake(a.lifecycle.Context); err != nil {
			return nil, a.admissionError(err, sessionFirst)
		}
	}
	s := a.runtime
	s.mu.Lock()
	a.mu.Lock()
	// Preparing children reads no conversation; only a fork needs the agent awake.
	if err := a.idleAdmissionErrorLocked(idleAdmission{order: sessionFirst, action: actionPrepareChildren, conversation: fork}); err != nil {
		a.mu.Unlock()
		s.mu.Unlock()
		return nil, err
	}
	d := a.configuration.baseline
	var forkedContext forkSnapshot
	if fork {
		if err := a.conversation.history.validate(); err != nil {
			a.mu.Unlock()
			s.mu.Unlock()
			return nil, err
		}
		forkedContext = a.forkSnapshotLocked()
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
	if !s.childrenPending.Reserve(len(s.agents)-1, len(requests), s.workLimits.MaxSubagents) {
		a.mu.Unlock()
		s.mu.Unlock()
		return nil, ErrWorkCapacity
	}
	a.beginExclusiveLocked(AgentPreparingChildren)
	a.startActivityLocked(AgentActivityPreparingChild)
	a.lifecycle.InFlight.Add(1)
	s.inFlightWork.Add(1)
	a.mu.Unlock()
	s.mu.Unlock()
	defer a.lifecycle.InFlight.Done()
	defer s.inFlightWork.Done()
	var children []*Session
	var err error
	for i, definition := range definitions {
		child := a.newChild(definition)
		child.instruction = requests[i].Instruction
		if fork {
			child.initFork(forkedContext)
		}
		children = append(children, child)
		if err = child.initializeChild(child.lifecycle.Context); err != nil {
			break
		}
	}
	s.mu.Lock()
	a.mu.Lock()
	a.finishExclusiveLocked(AgentPreparingChildren)
	a.finishActivityLocked(AgentActivityPreparingChild)
	// An ending that interrupted the preparation is the reason to report.
	if ended := a.lifecycleErrorLocked(sessionFirst); ended != nil {
		err = ended
	}
	if err == nil && !subagents.CanPublish(len(s.agents)-1, len(requests), s.workLimits.MaxSubagents) {
		err = ErrWorkCapacity
	}
	if err == nil && s.checkpoint != nil {
		created := make([]AgentCheckpoint, 0, len(children))
		for _, child := range children {
			created = append(created, child.creationCheckpointLocked())
		}
		err = s.commitCheckpoint(Checkpoint{CreatedAgents: created})
	}
	if err == nil {
		s.childrenPending.Release(len(requests))
		for _, child := range children {
			s.agents = append(s.agents, child)
			s.agentIndex[child.id] = child
			if child.workQueue.inbox != nil {
				s.watchInbox(child)
			}
		}
	}
	a.mu.Unlock()
	s.mu.Unlock()
	if err != nil {
		for _, child := range children {
			child.discard()
		}
		s.mu.Lock()
		s.childrenPending.Release(len(requests))
		s.mu.Unlock()
		s.signal()
		return nil, err
	}
	s.signal()
	return children, nil
}

func (a *Session) spawn(d *preparedDefinition, name, instruction string, options SpawnOptions) (*Session, *sessionTask, error) {
	if err := a.lifecycleError(agentFirst); err != nil {
		return nil, nil, err
	}
	if !options.Lifetime.Valid() {
		return nil, nil, &ConfigError{fmt.Errorf("invalid child lifetime")}
	}
	var definition *preparedDefinition
	for _, child := range d.subagents {
		if child.name == name {
			definition = child
			break
		}
	}
	if !d.selected.Tools[subagents.SpawnName] {
		return nil, nil, fmt.Errorf("%s is disabled", subagents.SpawnName)
	}
	if definition == nil {
		return nil, nil, fmt.Errorf("unknown subagent %q", name)
	}
	return a.startChild(a.lifecycle.Context, definition, instruction, options, "")
}

func (a *Session) startChild(invocation context.Context, definition *preparedDefinition, instruction string, options SpawnOptions, forkCallID string) (*Session, *sessionTask, error) {
	s := a.runtime
	if len(instruction) > s.limits.MaxBytes {
		return nil, nil, messaging.ErrFull
	}
	s.mu.Lock()
	if err := a.lifecycleError(agentFirst); err != nil {
		s.mu.Unlock()
		return nil, nil, err
	}
	if !s.childrenPending.CanReserve(len(s.agents)-1, 1, s.workLimits.MaxSubagents) {
		s.mu.Unlock()
		return nil, nil, ErrWorkCapacity
	}
	a.mu.Lock()
	if err := a.state.admit(actionBackground); err != nil {
		a.mu.Unlock()
		s.mu.Unlock()
		return nil, nil, err
	}
	parentTask := a.activeTaskLocked()
	var forkedContext forkSnapshot
	if forkCallID != "" {
		if parentTask == nil || !a.isForkCallLocked(forkCallID) {
			a.mu.Unlock()
			s.mu.Unlock()
			return nil, nil, ErrBusy
		}
		definition = a.configuration.baseline
		forkedContext = a.forkSnapshotLocked()
		forkedContext.history.messages = forkedContext.history.messages[:len(forkedContext.history.messages)-1]
	}
	a.mu.Unlock()
	var parentCtx context.Context
	if options.Lifetime == work.RunLifetime {
		if parentTask == nil {
			s.mu.Unlock()
			return nil, nil, fmt.Errorf("run-lifetime child requires an active session run")
		}
		parentCtx = parentTask.ctx
	}
	s.childrenPending.Add(1)
	s.inFlightWork.Add(1)
	a.lifecycle.InFlight.Add(1)
	s.mu.Unlock()
	defer s.inFlightWork.Done()
	defer a.lifecycle.InFlight.Done()
	defer a.beginActivity(AgentActivityPreparingChild)()
	initializationCtx := invocation
	if parentCtx != nil {
		initializationCtx = parentCtx
	}
	child := a.newChild(definition)

	if forkCallID != "" {
		child.initFork(forkedContext)
	}
	published := false
	defer func() {
		if published {
			return
		}
		child.discard()
		s.mu.Lock()
		s.childrenPending.Release(1)
		s.mu.Unlock()
		s.signal()
	}()
	err := child.initializeChild(initializationCtx)
	var taskID string
	if err == nil {
		taskID, err = s.NewID(initializationCtx, "task")
	}
	s.mu.Lock()
	if ended := a.lifecycleError(agentFirst); ended != nil {
		err = ended
	}
	if err == nil {
		err = initializationCtx.Err()
	}
	if err == nil && !subagents.CanPublish(len(s.agents)-1, 1, s.workLimits.MaxSubagents) {
		err = ErrWorkCapacity
	}
	if err != nil {
		s.mu.Unlock()
		return nil, nil, err
	}
	pending := pendingOperation{
		operation: Operation{Input: &UserMessage{Text: instruction}, Urgency: messaging.Urgent, Checkpoint: s.checkpoint != nil},
		handle:    &OperationHandle{done: make(chan struct{})}, bytes: len(instruction),
	}
	if pending.operation.Checkpoint {
		pending.handle.id = OperationID(identity.Opaque())
	}
	child.workQueue.pending = append(child.workQueue.pending, pending)
	child.workQueue.pendingBytes = len(instruction)
	child.mu.Lock()
	task, err := s.startTaskLocked(child, parentCtx, taskID, operationCheckpoint(child.id, pending, OperationPending, nil), false)
	child.mu.Unlock()
	if err != nil {
		s.mu.Unlock()
		return nil, nil, err
	}
	s.childrenPending.Release(1)
	s.agents = append(s.agents, child)
	s.agentIndex[child.id] = child
	published = true
	if child.workQueue.inbox != nil {
		s.watchInbox(child)
	}
	s.mu.Unlock()
	s.signal()
	return child, task, err
}

// newChild creates an unpublished child of a from definition, bound to the
// definition's tool session. A fork then takes its parent's bindings instead.
func (a *Session) newChild(definition *preparedDefinition) *Session {
	child := newNode(a.runtime, a.id, "", a.lifecycle.Context)
	child.configuration.path = append(slices.Clone(a.configuration.path), definition.name)
	child.configuration.baseline, child.configuration.toolSessionBindings = definition, initialToolSessionBindings(definition)
	return child
}

func (a *Session) initializeChild(ctx context.Context) error {
	if err := a.initializeResources(ctx); err != nil {
		return err
	}
	id, err := a.runtime.NewID(ctx, identity.AgentPrefix(a.configuration.baseline.name))
	if err != nil {
		return err
	}
	a.id = id
	initialFacts := a.definitionFacts(a.configuration.baseline, a.configuration.loadedTools)
	if a.agentContext.catalog == nil {
		a.agentContext.catalog = initialFacts
	} else {
		a.agentContext.catalog[runtime.IdentityKey] = initialFacts[runtime.IdentityKey]
		if a.agentContext.seeded && slices.Contains(a.configuration.baseline.parameters.SystemPromptSections, runtime.IdentitySection) {
			a.agentContext.revision++
			a.conversation.history.appendEntry(catalogEntry(initialFacts[runtime.IdentityKey], a.agentContext.revision, false, false))
		}
	}
	a.lifecycle.Context = a.telemetry.Start(a.lifecycle.Context, a.runtime.tracing, id, a.parentID)
	if err := a.openTranscript(a.runtime.transcriptDir); err != nil {
		return err
	}
	if a.runtime.broker != nil {
		a.workQueue.inbox, err = a.runtime.broker.Register(ctx, id)
	}
	return err
}

func (a *Session) spawnTool(d *preparedDefinition) tool.Tool {
	children := make([]subagents.Definition, 0, len(d.subagents))
	for _, child := range d.subagents {
		children = append(children, subagents.Definition{Name: child.name, Description: child.description})
	}
	return subagents.SpawnTool(children, func(name, instruction string) (string, error) {
		child, _, err := a.spawn(d, name, instruction, SpawnOptions{Lifetime: d.parameters.SubagentLifetime})
		if err != nil {
			return "", err
		}
		return child.ID(), nil
	})
}

func (a *Session) isForkCallLocked(id string) bool {
	if a.conversation.history.tail == nil {
		return false
	}
	for _, call := range a.conversation.history.tail.value.Message.ToolCalls().All() {
		if call.ID() == id && call.Name() == subagents.ForkName {
			return true
		}
	}
	return false
}

type forkSnapshot struct {
	history              ContextWindow
	loaded               map[string]bool
	toolExposureVersions map[string]uint64
	toolSessionBindings  map[string]string
	catalog              map[string]RuntimeCatalogFact
	revision             uint64
	seeded               bool
	definitionPath       []string
}

func (a *Session) forkSnapshotLocked() forkSnapshot {
	return forkSnapshot{history: a.conversation.history.snapshot(), loaded: maps.Clone(a.configuration.loadedTools),
		toolExposureVersions: maps.Clone(a.configuration.toolExposureVersions),
		toolSessionBindings:  maps.Clone(a.configuration.toolSessionBindings),
		catalog:              maps.Clone(a.agentContext.catalog),
		revision:             a.agentContext.revision, seeded: a.agentContext.seeded, definitionPath: a.configuration.path}
}

func (a *Session) initFork(snapshot forkSnapshot) {
	a.configuration.path = snapshot.definitionPath
	a.workQueue.awaitAssignment = true
	a.configuration.loadedTools = maps.Clone(snapshot.loaded)
	a.configuration.toolExposureVersions = maps.Clone(snapshot.toolExposureVersions)
	a.configuration.toolSessionBindings = maps.Clone(snapshot.toolSessionBindings)
	a.agentContext.catalog = maps.Clone(snapshot.catalog)
	maps.DeleteFunc(a.agentContext.catalog, func(key string, _ RuntimeCatalogFact) bool {
		return runtime.InSection(key, runtime.ChannelsSection)
	})
	a.agentContext.revision, a.agentContext.seeded = snapshot.revision, snapshot.seeded
	for _, message := range snapshot.history.messages {
		if message.Runtime.Key != runtime.IdentityKey && !runtime.InSection(message.Runtime.Key, runtime.ChannelsSection) && message.Kind != RuntimeContinuationKind {
			a.conversation.history.appendEntry(message)
		}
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

func (forkAgentTool) Definition() tool.Definition { return subagents.ForkDefinition() }

func (t forkAgentTool) Execute(ctx tool.Context, raw json.RawMessage) (tool.Result, error) {
	var launch func(string) (string, error)
	if t.agent != nil {
		launch = func(instruction string) (string, error) {
			child, _, err := t.agent.startChild(ctx, nil, instruction, SpawnOptions{Lifetime: work.SessionLifetime}, ctx.CallID)
			if err != nil {
				return "", err
			}
			return child.ID(), nil
		}
	}
	return subagents.ExecuteFork(ctx, raw, launch)
}
