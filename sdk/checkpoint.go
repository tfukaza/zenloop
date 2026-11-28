package sdk

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/work"
)

// ErrCheckpoint identifies a failed host checkpoint write.
var ErrCheckpoint = errors.New("session checkpoint")

// Checkpoint contains one recoverable state transition. A host persists all
// fields of the transition together before returning success.
type Checkpoint struct {
	SessionID     string               `json:"session_id"`
	Agent         *AgentCheckpoint     `json:"agent,omitempty"`
	CreatedAgents []AgentCheckpoint    `json:"created_agents,omitempty"`
	Context       *ContextCheckpoint   `json:"context,omitempty"`
	Operation     *OperationCheckpoint `json:"operation,omitempty"`
	Task          *TaskCheckpoint      `json:"task,omitempty"`
	Work          *WorkCheckpoint      `json:"work,omitempty"`
}

// AgentCheckpoint retains identity and lifecycle metadata. RestoreState also
// supplies its reconstructed conversation in Messages.
type AgentCheckpoint struct {
	ID                 string              `json:"id"`
	Forked             bool                `json:"forked,omitempty"`
	ForkRootBinding    bool                `json:"fork_root_binding,omitempty"`
	ParentID           string              `json:"parent_id,omitempty"`
	Name               string              `json:"name"`
	Description        string              `json:"description,omitempty"`
	Model              string              `json:"model"`
	Status             AgentStatus         `json:"status"`
	ActiveTaskID       string              `json:"active_task_id,omitempty"`
	Started            bool                `json:"started"`
	InitialInstruction string              `json:"initial_instruction,omitempty"`
	DefinitionDigest   string              `json:"definition_digest,omitempty"`
	Binding            json.RawMessage     `json:"binding,omitempty"`
	LoadedTools        []string            `json:"loaded_tools,omitempty"`
	Messages           []CheckpointMessage `json:"messages,omitempty"`
}

// ContextCheckpoint appends complete context units or replaces the agent window.
type ContextCheckpoint struct {
	AgentID  string              `json:"agent_id"`
	Replace  bool                `json:"replace,omitempty"`
	Messages []CheckpointMessage `json:"messages"`
}

// OperationCheckpoint retains user input and its admission or application status.
type OperationCheckpoint struct {
	ID      OperationID       `json:"id"`
	AgentID string            `json:"agent_id"`
	TaskID  string            `json:"task_id,omitempty"`
	Status  string            `json:"status"`
	Error   string            `json:"error,omitempty"`
	Input   UserMessage       `json:"input"`
	Urgency messaging.Urgency `json:"urgency"`
}

// TaskCheckpoint contains a retained assignment and its outcome.
type TaskCheckpoint struct {
	Info   work.Info  `json:"info"`
	Status TaskStatus `json:"status"`
	Result TaskResult `json:"result,omitzero"`
	Error  string     `json:"error,omitempty"`
}

// WorkCheckpoint contains a retained background tool and its outcome.
type WorkCheckpoint struct {
	Info   work.Info   `json:"info"`
	Result tool.Result `json:"result,omitzero"`
	Error  string      `json:"error,omitempty"`
}

// RestoreState supplies the saved agent tree in parent-first order.
type RestoreState struct {
	Agents []AgentCheckpoint
	Tasks  []TaskCheckpoint
	Work   []WorkCheckpoint
}

// CheckpointMessage preserves the display value and its opaque provider replay.
type CheckpointMessage ContextMessage

type checkpointReplay struct {
	Provider string       `json:"provider"`
	Model    string       `json:"model"`
	Endpoint string       `json:"endpoint"`
	Blocks   []model.JSON `json:"blocks"`
}

type checkpointMessageJSON struct {
	ID      MessageID         `json:"id"`
	Kind    string            `json:"kind,omitempty"`
	Message model.Message     `json:"message"`
	Replay  *checkpointReplay `json:"replay,omitempty"`
}

// MarshalJSON encodes the replay independently of the display message.
func (m CheckpointMessage) MarshalJSON() ([]byte, error) {
	out := checkpointMessageJSON{ID: m.ID, Kind: m.Kind, Message: m.Message}
	if replay := m.Message.Replay(); !replay.Empty() {
		blocks := make([]model.JSON, 0, replay.Blocks().Len())
		for _, block := range replay.Blocks().All() {
			blocks = append(blocks, block)
		}
		out.Replay = &checkpointReplay{replay.Provider(), replay.Model(), replay.Endpoint(), blocks}
	}
	return json.Marshal(out)
}

// UnmarshalJSON reattaches opaque provider replay to the immutable message.
func (m *CheckpointMessage) UnmarshalJSON(data []byte) error {
	var in checkpointMessageJSON
	if err := json.Unmarshal(data, &in); err != nil {
		return err
	}
	if r := in.Replay; r != nil {
		if r.Provider == "" {
			return errors.New("checkpoint replay provider is required")
		}
		in.Message = in.Message.WithReplay(model.NewReplay(r.Provider, r.Model, r.Endpoint, r.Blocks))
	}
	*m = CheckpointMessage{ID: in.ID, Kind: in.Kind, Message: in.Message}
	return nil
}

func (s *sessionRuntime) commitCheckpoint(record Checkpoint) error {
	if s.checkpoint == nil {
		return nil
	}
	record.SessionID = s.id
	s.checkpointMu.Lock()
	defer s.checkpointMu.Unlock()
	if s.checkpointErr == nil {
		if err := s.checkpoint(record); err != nil {
			s.checkpointErr = fmt.Errorf("%w: %w", ErrCheckpoint, err)
		}
	}
	return s.checkpointErr
}

func (s *sessionRuntime) checkpointFailure() error {
	s.checkpointMu.Lock()
	defer s.checkpointMu.Unlock()
	return s.checkpointErr
}

func (a *Session) agentCheckpointLocked() AgentCheckpoint {
	return a.agentMetadataLocked(a.preparedDefinition)
}

func (a *Session) agentMetadataLocked(definition *preparedDefinition) AgentCheckpoint {
	snapshot := a.snapshotLocked()
	var modelID string
	if definition.parameters.Model != nil {
		modelID = definition.parameters.Model.ModelID()
	}
	loaded := make([]string, 0, len(a.loadedTools))
	for name, enabled := range a.loadedTools {
		if enabled && definition.deferredNames[name] && definition.selected.Tools[name] {
			loaded = append(loaded, name)
		}
	}
	slices.Sort(loaded)
	return AgentCheckpoint{
		ID: a.id, ParentID: a.parentID, Forked: a.forked, ForkRootBinding: a.forkRootBinding, Name: definition.name, Description: definition.description,
		Model: modelID, Status: snapshot.Status, ActiveTaskID: snapshot.ActiveTaskID,
		Started: a.started, InitialInstruction: a.initialInstruction, LoadedTools: loaded,
	}
}

func (a *Session) commitAgentLocked() error {
	if a.session.checkpoint == nil {
		return nil
	}
	agent := a.boundCheckpointLocked(a.preparedDefinition)
	return a.session.commitCheckpoint(Checkpoint{Agent: &agent})
}

func (a *Session) boundCheckpointLocked(d *preparedDefinition) AgentCheckpoint {
	agent := a.agentMetadataLocked(d)
	agent.DefinitionDigest = d.checkpointDigest()
	agent.Binding = slices.Clone(d.checkpointBinding)
	return agent
}

func (a *Session) creationCheckpointLocked() AgentCheckpoint {
	checkpoint := a.boundCheckpointLocked(a.preparedDefinition)
	for node := a.history.head; node != nil; node = node.next {
		checkpoint.Messages = append(checkpoint.Messages, CheckpointMessage(node.value))
	}
	return checkpoint
}

// checkpointDigest checks the effective portable configuration after rebinding.
func (d *preparedDefinition) checkpointDigest() string {
	parameters := d.parameters
	parameters.Model = nil
	enabled := func(set map[string]bool) []string {
		var names []string
		for name, on := range set {
			if on {
				names = append(names, name)
			}
		}
		slices.Sort(names)
		return names
	}
	tools := d.tools.Names()
	slices.Sort(tools)
	var deferred []string
	for _, name := range tools {
		if d.deferredNames[name] {
			deferred = append(deferred, name)
		}
	}
	input := struct {
		Parameters   agentctx.AgentParameters
		Policy       CapabilityPolicy
		Skills       []string
		Subagents    []string
		Tools        []string
		Deferred     []string
		OutputSchema map[string]any
	}{
		parameters, d.policy, enabled(d.selected.Skills), enabled(d.selected.Subagents), tools, deferred, d.outputSchema,
	}
	data, err := json.Marshal(input)
	if err != nil {
		// Definition validation already limits the schema to JSON values.
		panic(err)
	}
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

func validCheckpointIdentity(id string) bool {
	return filepath.IsLocal(id) && filepath.Base(id) == id && !strings.ContainsAny(id, "\\") && len(id) <= messaging.MaxAgentIDBytes
}

func (a *Session) restoreCheckpoint(saved AgentCheckpoint) error {
	if saved.Name != a.name || saved.Description != a.description || a.parameters.Model.ModelID() != saved.Model ||
		(saved.DefinitionDigest != "" && saved.DefinitionDigest != a.preparedDefinition.checkpointDigest()) {
		return fmt.Errorf("agent %q no longer matches its saved definition", saved.ID)
	}
	for _, message := range saved.Messages {
		if message.ID == "" || a.history.nodes[message.ID] != nil {
			return fmt.Errorf("agent %q has a missing or duplicate message ID", saved.ID)
		}
		a.history.appendEntry(ContextMessage(message))
	}
	if err := a.history.validate(); err != nil {
		return fmt.Errorf("agent %q: %w", saved.ID, err)
	}
	switch saved.Status {
	case AgentIdle, AgentRunning, AgentStopped, AgentFailed:
	default:
		return fmt.Errorf("agent %q has an invalid saved status %q", saved.ID, saved.Status)
	}
	a.awaitAssignment = true
	a.started = saved.Started
	a.forked, a.forkRootBinding = saved.Forked, saved.ForkRootBinding
	a.initialInstruction = saved.InitialInstruction
	a.failed = saved.Status == AgentFailed
	a.suppressResume = saved.Status == AgentStopped
	if len(saved.LoadedTools) > 0 {
		a.loadedTools = make(map[string]bool, len(saved.LoadedTools))
		for _, name := range saved.LoadedTools {
			if !a.deferredNames[name] {
				return fmt.Errorf("agent %q: deferred tool %q is unavailable", saved.ID, name)
			}
			a.loadedTools[name] = true
		}
	}
	return nil
}

func (s *sessionRuntime) restoreAgents(saved RestoreState, resolve func(context.Context, AgentCheckpoint) (*Agent, error)) error {
	known := map[string]bool{s.root.id: true}
	for _, entry := range saved.Agents[1:] {
		if !validCheckpointIdentity(entry.ID) || known[entry.ID] || !known[entry.ParentID] {
			return fmt.Errorf("invalid saved agent %q under %q", entry.ID, entry.ParentID)
		}
		known[entry.ID] = true
		parent := s.agentIndex[entry.ParentID]
		if entry.Status == AgentDeleted || entry.Status == AgentDeleting {
			continue
		}
		if parent == nil {
			return fmt.Errorf("missing active parent %q for %q", entry.ParentID, entry.ID)
		}
		ctx, cancel := context.WithCancel(parent.ctx)
		child := &Session{session: s, parentID: parent.id, id: entry.ID, ctx: ctx, cancel: cancel}
		if err := child.restoreDefinition(parent, entry, resolve); err != nil {
			return err
		}
		if err := child.restoreCheckpoint(entry); err != nil {
			return err
		}
		s.agents = append(s.agents, child)
		s.agentIndex[child.id] = child
	}
	return nil
}

func (a *Session) restoreDefinition(parent *Session, entry AgentCheckpoint, resolve func(context.Context, AgentCheckpoint) (*Agent, error)) error {
	if resolve != nil && len(entry.Binding) > 0 {
		recipe, err := resolve(a.ctx, entry)
		if err != nil {
			return fmt.Errorf("saved agent %q: %w", entry.ID, err)
		}
		if recipe == nil {
			return fmt.Errorf("saved agent %q has no resolved definition", entry.ID)
		}
		owned := *recipe
		owned.CheckpointBinding = slices.Clone(entry.Binding)
		definition, err := prepareDefinitionsWithPolicy(a.ctx, &owned, a.session.policy)
		if err != nil {
			return err
		}
		a.preparedDefinition = definition
	} else if entry.Forked {
		a.preparedDefinition = parent.preparedDefinition
	} else {
		idx := slices.IndexFunc(parent.catalogSubagents, func(d *preparedDefinition) bool { return d.name == entry.Name })
		if idx < 0 {
			return fmt.Errorf("saved agent %q: definition %q is unavailable", entry.ID, entry.Name)
		}
		a.preparedDefinition = parent.catalogSubagents[idx]
	}
	return a.initializeResources(a.ctx)
}

func savedError(message string) error {
	if message == "" {
		return nil
	}
	return errors.New(message)
}

func (s *sessionRuntime) restoreOutcomes(saved RestoreState) {
	for _, entry := range saved.Tasks {
		status, err := entry.Status, savedError(entry.Error)
		if status == TaskRunning {
			status, err = TaskInterrupted, errors.New("task interrupted by shutdown")
		}
		task := &Task{id: entry.Info.ID, agentID: entry.Info.AgentID, sessionID: s.id,
			info: entry.Info, status: status, result: entry.Result.clone(), err: err,
			done: make(chan struct{}), cancel: func() {}}
		close(task.done)
		s.tasks = append(s.tasks, task)
		if agent := s.agentIndex[task.agentID]; agent != nil {
			for node := agent; node != nil; node = s.agentIndex[node.parentID] {
				task.ancestors = append(task.ancestors, node.id)
			}
			agent.tasks = append(agent.tasks, task)
		}
		if entry.Info.InvokedByAgentID != "" {
			s.work = append(s.work, task)
			if parent := s.agentIndex[entry.Info.InvokedByAgentID]; parent != nil {
				parent.invoked = append(parent.invoked, task)
			}
		}
	}
	for _, entry := range saved.Work {
		err := savedError(entry.Error)
		if entry.Info.Status == work.Running {
			entry.Info.Status, err = work.Interrupted, errors.New("tool interrupted by shutdown")
		}
		run := &ToolRun{info: entry.Info, data: entry.Result.Clone(), err: err, done: make(chan struct{}), cancel: func() {}}
		close(run.done)
		s.work = append(s.work, run)
		if agent := s.agentIndex[entry.Info.InvokedByAgentID]; agent != nil {
			agent.invoked = append(agent.invoked, run)
		}
	}
}

func operationCheckpoint(agentID string, p pendingOperation, taskID, status string, err error) *OperationCheckpoint {
	if !p.operation.Checkpoint {
		return nil
	}
	record := &OperationCheckpoint{ID: p.handle.id, AgentID: agentID, TaskID: taskID, Status: status, Urgency: p.operation.Urgency}
	if p.operation.Input != nil {
		record.Input = *p.operation.Input
		record.Input.Content = slices.Clone(record.Input.Content)
	} else {
		record.Input.Text = *p.operation.Message
	}
	if err != nil {
		record.Error = err.Error()
	}
	return record
}

func (s *sessionRuntime) commitOperation(agentID string, p pendingOperation, taskID, status string, err error) error {
	if s.checkpoint == nil {
		return nil
	}
	if operation := operationCheckpoint(agentID, p, taskID, status, err); operation != nil {
		return s.commitCheckpoint(Checkpoint{Operation: operation})
	}
	return nil
}

func (a *Session) transitionLocked(entry ContextMessage, operation *OperationCheckpoint, next *preparedDefinition) (*Checkpoint, error) {
	record := Checkpoint{Operation: operation}
	if next != nil {
		agent := a.boundCheckpointLocked(next)
		record.Agent = &agent
	}
	var messages []CheckpointMessage
	switch {
	case entry.Message.Role() == "":
		return &record, nil
	case entry.Message.Role() == model.Assistant && entry.Message.ToolCalls().Len() > 0:
		// Keep an unmatched call out of the recoverable model context.
		return nil, a.session.checkpointFailure()
	case entry.Message.Role() == model.Tool:
		if len(a.loadedTools) > 0 {
			metadata := a.agentCheckpointLocked()
			record.Agent = &metadata
		}
		if prior := a.history.tail; prior != nil {
			if width, err := validateUnit(prior.value, &entry); err == nil && width == 2 {
				messages = []CheckpointMessage{CheckpointMessage(prior.value)}
			}
		}
		if len(messages) == 0 {
			return nil, fmt.Errorf("%w: tool response has no matching call", ErrCheckpoint)
		}
	}
	messages = append(messages, CheckpointMessage(entry))
	record.Context = &ContextCheckpoint{AgentID: a.id, Messages: messages}
	return &record, nil
}
