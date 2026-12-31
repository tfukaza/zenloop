package sdk

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/tfukaza/zenloop/sdk/internal/lifecycle"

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
	// RecordOnly saves this child's answers in its parent without starting an
	// idle parent. An active parent can read the answers at a run boundary.
	RecordOnly bool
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
		if err := a.wake(a.lifetime.Context); err != nil {
			return nil, a.admissionError(err, sessionFirst)
		}
	}
	s := a.runtime
	s.mu.Lock()
	a.mu.Lock()
	// Preparing children reads no conversation; only a fork needs the agent awake.
	if err := a.idleAdmissionErrorLocked(idleAdmission{order: sessionFirst, conversation: fork}); err != nil {
		a.mu.Unlock()
		s.mu.Unlock()
		return nil, err
	}
	d := a.definition.baseline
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
	a.reserved = true
	a.startActivityLocked(AgentActivityPreparingChild)
	a.lifetime.InFlight.Add(1)
	s.inFlightWork.Add(1)
	a.mu.Unlock()
	s.mu.Unlock()
	defer a.lifetime.InFlight.Done()
	defer s.inFlightWork.Done()
	var children []*Session
	var err error
	for i, definition := range definitions {
		child := a.newChild(definition)
		child.instruction = requests[i].Instruction
		child.recordOnly = requests[i].RecordOnly
		if fork {
			child.initFork(forkedContext)
		}
		children = append(children, child)
		if err = child.initializeChild(child.lifetime.Context); err != nil {
			break
		}
	}
	s.mu.Lock()
	a.mu.Lock()
	a.reserved = false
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
			if child.delivery.inbox != nil {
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
	return a.startChild(a.lifetime.Context, definition, instruction, options, "")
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
	if a.state == lifecycle.Retiring {
		a.mu.Unlock()
		s.mu.Unlock()
		return nil, nil, ErrBusy
	}
	parentTask := a.activeTaskLocked()
	var forkedContext forkSnapshot
	if forkCallID != "" {
		if parentTask == nil || !a.isForkCallLocked(forkCallID) {
			a.mu.Unlock()
			s.mu.Unlock()
			return nil, nil, ErrBusy
		}
		definition = a.definition.baseline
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
	a.lifetime.InFlight.Add(1)
	s.mu.Unlock()
	defer s.inFlightWork.Done()
	defer a.lifetime.InFlight.Done()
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
	child.delivery.pending = append(child.delivery.pending, pending)
	child.delivery.pendingBytes = len(instruction)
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
	if child.delivery.inbox != nil {
		s.watchInbox(child)
	}
	s.mu.Unlock()
	s.signal()
	return child, task, err
}

// newChild creates an unpublished child of a from definition, bound to the
// definition's tool session. A fork then takes its parent's bindings instead.
func (a *Session) newChild(definition *preparedDefinition) *Session {
	child := newNode(a.runtime, a.id, "", a.lifetime.Context)
	child.definition.baseline, child.definition.toolSessionBindings = definition, initialToolSessionBindings(definition)
	return child
}

func (a *Session) initializeChild(ctx context.Context) error {
	if err := a.initializeResources(ctx); err != nil {
		return err
	}
	id, err := a.runtime.NewID(ctx, identity.AgentPrefix(a.definition.baseline.name))
	if err != nil {
		return err
	}
	a.id = id
	initialFacts := a.definitionFacts(a.definition.baseline, a.definition.loadedTools)
	if a.runtimeContext.catalog == nil {
		a.runtimeContext.catalog = initialFacts
	} else {
		a.runtimeContext.catalog[runtime.IdentityKey] = initialFacts[runtime.IdentityKey]
		if a.runtimeContext.seeded && slices.Contains(a.definition.baseline.parameters.SystemPromptSections, runtime.IdentitySection) {
			a.runtimeContext.revision++
			a.conversation.history.appendEntry(catalogEntry(initialFacts[runtime.IdentityKey], a.runtimeContext.revision, false, false))
		}
	}
	a.lifetime.Context = a.telemetry.Start(a.lifetime.Context, a.runtime.tracing, id, a.parentID)
	if err := a.openTranscript(a.runtime.transcriptDir); err != nil {
		return err
	}
	if a.runtime.broker != nil {
		a.delivery.inbox, err = a.runtime.broker.Register(ctx, id)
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
	kind                 ForkKind
}

func (a *Session) forkSnapshotLocked() forkSnapshot {
	kind := ForkFromChildDefinition
	if a.parentID == "" || a.forkKind == ForkFromRootDefinition {
		kind = ForkFromRootDefinition
	}
	return forkSnapshot{history: a.conversation.history.snapshot(), loaded: maps.Clone(a.definition.loadedTools),
		toolExposureVersions: maps.Clone(a.definition.toolExposureVersions),
		toolSessionBindings:  maps.Clone(a.definition.toolSessionBindings),
		catalog:              maps.Clone(a.runtimeContext.catalog),
		revision:             a.runtimeContext.revision, seeded: a.runtimeContext.seeded, kind: kind}
}

func (a *Session) initFork(snapshot forkSnapshot) {
	a.forkKind = snapshot.kind
	a.delivery.awaitAssignment = true
	a.definition.loadedTools = maps.Clone(snapshot.loaded)
	a.definition.toolExposureVersions = maps.Clone(snapshot.toolExposureVersions)
	a.definition.toolSessionBindings = maps.Clone(snapshot.toolSessionBindings)
	a.runtimeContext.catalog = maps.Clone(snapshot.catalog)
	maps.DeleteFunc(a.runtimeContext.catalog, func(key string, _ RuntimeCatalogFact) bool {
		return runtime.InSection(key, runtime.ChannelsSection)
	})
	a.runtimeContext.revision, a.runtimeContext.seeded = snapshot.revision, snapshot.seeded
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
