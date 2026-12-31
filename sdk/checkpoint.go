package sdk

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/capability"
	"github.com/tfukaza/zenloop/sdk/internal/checkpoint"
	"github.com/tfukaza/zenloop/sdk/internal/lifecycle"
	"github.com/tfukaza/zenloop/sdk/internal/providerbinding"
	"github.com/tfukaza/zenloop/sdk/internal/runtime"
	"github.com/tfukaza/zenloop/sdk/internal/toolreplay"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/work"
)

// Checkpoint contains one recoverable state transition. A host persists all
// fields of the transition together before returning success.
type Checkpoint struct {
	SessionID     string            `json:"session_id"`
	Agent         *AgentCheckpoint  `json:"agent,omitempty"`
	CreatedAgents []AgentCheckpoint `json:"created_agents,omitempty"`
	// DeletedAgents makes an entire subtree unrecoverable in one transition.
	DeletedAgents []string             `json:"deleted_agents,omitempty"`
	Context       *ContextCheckpoint   `json:"context,omitempty"`
	Operation     *OperationCheckpoint `json:"operation,omitempty"`
	Work          *WorkCheckpoint      `json:"work,omitempty"`
}

// ForkKind records the source of a fork's definition.
type ForkKind string

const (
	ForkNone                ForkKind = "none"
	ForkFromRootDefinition  ForkKind = "root_definition"
	ForkFromChildDefinition ForkKind = "child_definition"
)

// AgentCheckpoint retains identity and recoverable lifecycle metadata. An
// update with an empty Status leaves the previous Status and RunStatus
// unchanged. RestoreState supplies the merged metadata and conversation.
type AgentCheckpoint struct {
	ID                   string                 `json:"id"`
	ForkKind             ForkKind               `json:"fork_kind"`
	ParentID             string                 `json:"parent_id,omitempty"`
	Name                 string                 `json:"name"`
	Description          string                 `json:"description,omitempty"`
	Model                string                 `json:"model"`
	Status               AgentStatus            `json:"status,omitempty"`
	RunStatus            work.Status            `json:"run_status,omitempty"`
	RecordOnly           bool                   `json:"record_only,omitempty"`
	InitialInstruction   string                 `json:"initial_instruction,omitempty"`
	DefinitionDigest     string                 `json:"definition_digest,omitempty"`
	Binding              json.RawMessage        `json:"binding,omitempty"`
	LoadedTools          []LoadedToolCheckpoint `json:"loaded_tools,omitempty"`
	ToolExposureVersions map[string]uint64      `json:"tool_exposure_versions,omitempty"`
	ToolSessionBindings  map[string]string      `json:"tool_session_bindings,omitempty"`
	Messages             []CheckpointMessage    `json:"messages,omitempty"`
	RuntimeCatalog       []RuntimeCatalogFact   `json:"runtime_catalog,omitempty"`
	RuntimeRevision      uint64                 `json:"runtime_revision,omitempty"`
	RuntimeSeeded        bool                   `json:"runtime_seeded,omitempty"`
}

// ValidateForkKind checks the definition origin before restore or inspection.
func (a AgentCheckpoint) ValidateForkKind() error {
	switch a.ForkKind {
	case ForkNone:
		return nil
	case ForkFromRootDefinition, ForkFromChildDefinition:
		if a.ParentID != "" {
			return nil
		}
		return fmt.Errorf("saved root agent %q has fork kind %q", a.ID, a.ForkKind)
	default:
		return fmt.Errorf("saved agent %q has invalid fork kind %q", a.ID, a.ForkKind)
	}
}

// LoadedToolCheckpoint binds explicit loading to the authorized tool definition.
type LoadedToolCheckpoint struct {
	Name        string `json:"name"`
	Fingerprint string `json:"fingerprint"`
}

// ContextCheckpoint appends complete context units or replaces the agent window.
type ContextCheckpoint struct {
	AgentID  string              `json:"agent_id"`
	Replace  bool                `json:"replace,omitempty"`
	Messages []CheckpointMessage `json:"messages"`
}

// OperationStatus is the durable disposition of an admitted user message. The
// SDK writes only the three values below; a host may record others for states
// the SDK does not own, such as input a previous process never applied.
type OperationStatus string

const (
	OperationPending  OperationStatus = "pending"
	OperationApplied  OperationStatus = "applied"
	OperationRejected OperationStatus = "rejected"
)

// OperationCheckpoint retains user input and its admission or application status.
type OperationCheckpoint struct {
	ID      OperationID       `json:"id"`
	AgentID string            `json:"agent_id"`
	Status  OperationStatus   `json:"status"`
	Error   string            `json:"error,omitempty"`
	Input   UserMessage       `json:"input"`
	Urgency messaging.Urgency `json:"urgency"`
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
	ID              MessageID            `json:"id"`
	Kind            string               `json:"kind,omitempty"`
	Message         model.Message        `json:"message"`
	Replay          *checkpointReplay    `json:"replay,omitempty"`
	ProviderCallIDs map[string]string    `json:"provider_call_ids,omitempty"`
	Runtime         RuntimeContextRecord `json:"runtime,omitzero"`
	RunScope        string               `json:"run_scope,omitempty"`
	ToolState       *toolreplay.State    `json:"tool_state,omitempty"`
	ToolExposures   []ToolExposure       `json:"tool_exposures,omitempty"`
}

// MarshalJSON encodes the replay independently of the display message.
func (m CheckpointMessage) MarshalJSON() ([]byte, error) {
	out := checkpointMessageJSON{ID: m.ID, Kind: m.Kind, Message: m.Message, Runtime: m.Runtime, RunScope: m.Runtime.runID, ToolState: m.toolState, ToolExposures: m.toolExposures}
	if replay := m.Message.Replay(); !replay.Empty() {
		blocks := make([]model.JSON, 0, replay.Blocks().Len())
		for _, block := range replay.Blocks().All() {
			blocks = append(blocks, block)
		}
		out.Replay = &checkpointReplay{replay.Provider(), replay.Model(), replay.Endpoint(), blocks}
	}
	for _, call := range m.Message.ToolCalls().All() {
		if id := call.ProviderID(); id != "" {
			if out.ProviderCallIDs == nil {
				out.ProviderCallIDs = make(map[string]string)
			}
			out.ProviderCallIDs[call.ID()] = id
		}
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
	if len(in.ProviderCallIDs) > 0 {
		calls := make([]model.ToolCall, in.Message.ToolCalls().Len())
		for i, call := range in.Message.ToolCalls().All() {
			calls[i] = call.WithIdentity(call.ID(), in.ProviderCallIDs[call.ID()])
		}
		in.Message = in.Message.WithToolCalls(calls)
	}
	in.Runtime.runID = in.RunScope
	*m = CheckpointMessage{ID: in.ID, Kind: in.Kind, Message: in.Message, Runtime: in.Runtime, toolState: in.ToolState, toolExposures: in.ToolExposures}
	return nil
}

func (s *sessionRuntime) commitCheckpoint(record Checkpoint) error {
	record.SessionID = s.id
	return s.checkpoint.Commit(record)
}

func (a *Session) commitAgentLocked() error {
	if a.runtime.checkpoint == nil {
		return nil
	}
	agent := a.boundCheckpointLocked(a.definition.baseline)
	return a.runtime.commitCheckpoint(Checkpoint{Agent: &agent})
}

func (a *Session) agentCheckpointLocked() AgentCheckpoint {
	return a.agentMetadataLocked(a.definition.baseline)
}

func (a *Session) agentMetadataLocked(definition *preparedDefinition) AgentCheckpoint {
	status, runStatus := a.checkpointStatusLocked()
	var modelID string
	if definition.parameters.Model != nil {
		modelID = definition.parameters.Model.ModelID()
	}
	loaded := make([]LoadedToolCheckpoint, 0, len(a.definition.loadedTools))
	for _, name := range slices.Sorted(maps.Keys(a.definition.loadedTools)) {
		if a.definition.loadedTools[name] && sameDeferredTool(a.definition.baseline, definition, name) {
			loaded = append(loaded, LoadedToolCheckpoint{Name: name, Fingerprint: definition.deferredFingerprints[name]})
		}
	}
	return AgentCheckpoint{
		ID: a.id, ParentID: a.parentID, ForkKind: a.forkKind, Name: definition.name, Description: definition.description,
		Model: modelID, Status: status, RunStatus: runStatus, RecordOnly: a.recordOnly,
		InitialInstruction: a.instruction, LoadedTools: loaded,
		ToolExposureVersions: maps.Clone(a.definition.toolExposureVersions),
		ToolSessionBindings:  maps.Clone(a.definition.toolSessionBindings),
		RuntimeCatalog:       catalogFacts(a.runtimeContext.catalog), RuntimeRevision: a.runtimeContext.revision, RuntimeSeeded: a.runtimeContext.seeded,
	}
}

func (a *Session) checkpointStatusLocked() (AgentStatus, work.Status) {
	status := a.runStatusLocked()
	switch {
	case !a.state.Live():
		// Closing a runtime preserves the last recoverable state. A finishing
		// task supplies its own terminal state in the same record as its outcome.
		return "", ""
	case a.state == lifecycle.Stopping:
		return AgentRunning, status
	default:
		return AgentStatus(a.state.Status(status)), status
	}
}

func (a *Session) boundCheckpointLocked(d *preparedDefinition) AgentCheckpoint {
	agent := a.agentMetadataLocked(d)
	agent.DefinitionDigest = d.checkpointDigest()
	agent.Binding = slices.Clone(d.checkpointBinding)
	return agent
}

func (a *Session) creationCheckpointLocked() AgentCheckpoint {
	checkpoint := a.boundCheckpointLocked(a.definition.baseline)
	for node := a.conversation.history.head; node != nil; node = node.next {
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
	var deferred, hidden []string
	for _, name := range tools {
		if d.deferredNames[name] && !d.suggestedNames[name] {
			hidden = append(hidden, name)
		} else if d.deferredNames[name] {
			deferred = append(deferred, name)
		}
	}
	type attachment struct {
		Name, Description string
		Direct            bool
		AllowedTools      []string
	}
	var attachments []attachment
	for _, server := range d.mcpServers {
		attachments = append(attachments, attachment{server.Name, server.Description, server.Direct, server.AllowedTools})
	}
	var mcpModel *providerMCPModelBinding
	if len(d.catalogProviderMCP) > 0 {
		mcpModel = new(d.providerMCPModelBinding())
	}
	input := struct {
		Parameters   agentctx.AgentParameters
		Policy       capability.Policy
		Skills       []string
		Subagents    []string
		Tools        []string
		Deferred     []string
		Hidden       []string `json:",omitempty"`
		OutputSchema map[string]any
		ProviderMCP  []model.ProviderMCP      `json:",omitempty"`
		Namespaces   []model.ToolNamespace    `json:",omitempty"`
		MCPServers   []attachment             `json:",omitempty"`
		MCPModel     *providerMCPModelBinding `json:",omitempty"`
	}{
		parameters, d.policy, enabled(d.selected.Skills), enabled(d.selected.Subagents), tools, deferred, hidden, d.outputSchema, d.providerMCP, d.toolNamespaces, attachments, mcpModel,
	}
	data, err := json.Marshal(input)
	if err != nil {
		// Definition validation already limits the schema to JSON values.
		panic(err)
	}
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

func operationCheckpoint(agentID string, p pendingOperation, status OperationStatus, err error) *OperationCheckpoint {
	if !p.operation.Checkpoint {
		return nil
	}
	record := &OperationCheckpoint{ID: p.handle.id, AgentID: agentID, Status: status, Urgency: p.operation.Urgency}
	record.Input = *p.operation.Input
	record.Input.Content = slices.Clone(record.Input.Content)
	if err != nil {
		record.Error = err.Error()
	}
	return record
}

func (s *sessionRuntime) commitOperation(agentID string, p pendingOperation, status OperationStatus, err error) error {
	if s.checkpoint == nil {
		return nil
	}
	if operation := operationCheckpoint(agentID, p, status, err); operation != nil {
		return s.commitCheckpoint(Checkpoint{Operation: operation})
	}
	return nil
}

func (a *Session) transitionLocked(entry ContextMessage, operation *OperationCheckpoint) (*Checkpoint, error) {
	record := Checkpoint{Operation: operation}
	var messages []CheckpointMessage
	switch {
	case entry.Message.Role() == "":
		return &record, nil
	case entry.Message.Role() == model.Assistant && entry.Message.ToolCalls().Len() > 0:
		// Keep an unmatched call out of the recoverable model context.
		return nil, a.runtime.checkpoint.Err()
	case entry.Message.Role() == model.Tool:
		if len(a.definition.loadedTools) > 0 {
			metadata := a.agentCheckpointLocked()
			record.Agent = &metadata
		}
		if prior := a.conversation.history.tail; prior != nil {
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

func (a *Session) restoreCheckpoint(saved AgentCheckpoint) error {
	if saved.Name != a.definition.baseline.name || saved.Description != a.definition.baseline.description || a.definition.baseline.parameters.Model.ModelID() != saved.Model ||
		(saved.DefinitionDigest != "" && saved.DefinitionDigest != a.definition.baseline.checkpointDigest()) {
		return fmt.Errorf("agent %q no longer matches its saved definition", saved.ID)
	}
	bindings, _, err := providerbinding.BindToolSession(maps.Clone(saved.ToolSessionBindings), a.definition.baseline.toolBinding)
	if err != nil {
		return err
	}
	for _, message := range saved.Messages {
		if message.ID == "" || a.conversation.history.nodes[message.ID] != nil {
			return fmt.Errorf("agent %q has a missing or duplicate message ID", saved.ID)
		}
		a.conversation.history.appendEntry(ContextMessage(message))
	}
	if err := a.conversation.history.validate(); err != nil {
		return fmt.Errorf("agent %q: %w", saved.ID, err)
	}
	switch saved.Status {
	case AgentUnassigned:
		a.state = lifecycle.Unassigned
	case AgentIdle, AgentRunning:
		a.state = lifecycle.Open
	case AgentStopped:
		a.state = lifecycle.Stopped
	case AgentFailed:
		a.state = lifecycle.Failed
	default:
		return fmt.Errorf("agent %q has an invalid saved status %q", saved.ID, saved.Status)
	}
	if saved.RuntimeCatalog != nil || saved.RuntimeSeeded {
		a.runtimeContext.catalog = make(map[string]RuntimeCatalogFact, len(saved.RuntimeCatalog))
		a.runtimeContext.channels = make(map[string]RuntimeCatalogFact)
		for _, fact := range saved.RuntimeCatalog {
			a.runtimeContext.catalog[fact.Key] = fact
			if runtime.InSection(fact.Key, runtime.ChannelsSection) {
				a.runtimeContext.channels[fact.Key] = fact
			}
		}
	}
	a.runtimeContext.revision, a.runtimeContext.seeded = saved.RuntimeRevision, saved.RuntimeSeeded
	a.delivery.awaitAssignment = true
	a.forkKind = saved.ForkKind
	a.instruction = saved.InitialInstruction
	a.recordOnly = saved.RecordOnly
	if err := a.restoreRun(saved); err != nil {
		return err
	}
	a.definition.toolExposureVersions = maps.Clone(saved.ToolExposureVersions)
	a.definition.toolSessionBindings = bindings
	if len(saved.LoadedTools) > 0 {
		a.definition.loadedTools = make(map[string]bool, len(saved.LoadedTools))
		for _, entry := range saved.LoadedTools {
			if a.definition.baseline.deferredNames[entry.Name] && a.definition.baseline.selected.Tools[entry.Name] && entry.Fingerprint == a.definition.baseline.deferredFingerprints[entry.Name] {
				a.definition.loadedTools[entry.Name] = true
			}
		}
	}
	return nil
}

func (s *sessionRuntime) restoreAgents(saved RestoreState, resolve func(context.Context, AgentCheckpoint) (*Agent, error)) error {
	known := map[string]bool{s.root.id: true}
	for _, entry := range saved.Agents[1:] {
		if !checkpoint.ValidIdentity(entry.ID) || known[entry.ID] || !known[entry.ParentID] {
			return fmt.Errorf("invalid saved agent %q under %q", entry.ID, entry.ParentID)
		}
		known[entry.ID] = true
		parent := s.agentIndex[entry.ParentID]
		if entry.Status == AgentDeleted {
			continue
		}
		if parent == nil {
			return fmt.Errorf("missing active parent %q for %q", entry.ParentID, entry.ID)
		}
		child := newNode(s, parent.id, entry.ID, parent.lifetime.Context)
		if err := child.restoreDefinition(parent, entry, resolve); err != nil {
			child.discard()
			return err
		}
		if err := child.restoreCheckpoint(entry); err != nil {
			child.discard()
			return err
		}
		s.agents = append(s.agents, child)
		s.agentIndex[child.id] = child
	}
	return nil
}

func (a *Session) restoreDefinition(parent *Session, entry AgentCheckpoint, resolve func(context.Context, AgentCheckpoint) (*Agent, error)) error {
	if resolve != nil && len(entry.Binding) > 0 {
		recipe, err := resolve(a.lifetime.Context, entry)
		if err != nil {
			return fmt.Errorf("saved agent %q: %w", entry.ID, err)
		}
		if recipe == nil {
			return fmt.Errorf("saved agent %q has no resolved definition", entry.ID)
		}
		owned := *recipe
		owned.CheckpointBinding = slices.Clone(entry.Binding)
		definition, err := prepareDefinitions(a.lifetime.Context, &owned, a.runtime.policy)
		if err != nil {
			return err
		}
		a.definition.baseline = definition
	} else if entry.ForkKind != ForkNone {
		a.definition.baseline = parent.definition.baseline
	} else {
		idx := slices.IndexFunc(parent.definition.baseline.catalogSubagents, func(d *preparedDefinition) bool { return d.name == entry.Name })
		if idx < 0 {
			return fmt.Errorf("saved agent %q: definition %q is unavailable", entry.ID, entry.Name)
		}
		a.definition.baseline = parent.definition.baseline.catalogSubagents[idx]
	}
	return a.initializeResources(a.lifetime.Context)
}

// restoreRun restores the execution status. Answers in a restored conversation
// are available through its history, including reports delivered to its parent.
func (a *Session) restoreRun(saved AgentCheckpoint) error {
	status := saved.RunStatus
	if status == "" && (saved.Status == AgentUnassigned || saved.Status == AgentFailed) {
		return nil
	}
	invalid := func() error {
		return fmt.Errorf("agent %q has invalid run status %q for lifecycle %q", saved.ID, status, saved.Status)
	}
	if saved.Status == AgentUnassigned || saved.Status == AgentRunning && status != work.Running {
		return invalid()
	}
	var err error
	switch status {
	case work.Running, work.Interrupted:
		status, err = work.Interrupted, ErrRunInterrupted
	case work.Completed:
		err = ErrResultUnavailable
	case work.Failed:
		err = ErrAgentFailed
	case work.Canceled:
		err = context.Canceled
	default:
		return invalid()
	}
	task := &sessionTask{
		info: work.Info{ID: a.id, Kind: work.AgentKind, Name: a.definition.baseline.name, AgentID: a.id, InvokedByAgentID: a.parentID, Status: status},
		err:  err, done: make(chan struct{}), cancel: func() {}}
	close(task.done)
	a.currentTask = task
	return nil
}

func (s *sessionRuntime) restoreOutcomes(saved RestoreState) error {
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
	return nil
}

func savedError(message string) error {
	if message == "" {
		return nil
	}
	return errors.New(message)
}
