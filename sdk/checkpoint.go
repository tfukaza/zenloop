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
	"strings"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/capability"
	"github.com/tfukaza/zenloop/sdk/internal/checkpoint"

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

// AgentCheckpoint retains identity and recoverable lifecycle metadata.
// An empty State preserves the previous State and Task. RestoreState supplies
// the merged metadata and conversation.
type AgentCheckpoint struct {
	ID                 string          `json:"id"`
	ParentID           string          `json:"parent_id,omitempty"`
	Name               string          `json:"name"`
	Description        string          `json:"description,omitempty"`
	Model              string          `json:"model"`
	State              AgentState      `json:"state,omitempty"`
	Task               *TaskCheckpoint `json:"task,omitempty"`
	ResumeOnChildReply bool            `json:"resume_on_child_reply"`
	InitialInstruction string          `json:"initial_instruction,omitempty"`
	// DefinitionPath follows declared subagent names from the root definition.
	// An empty path selects the root definition, including for its forks.
	DefinitionPath       []string               `json:"definition_path"`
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

// TaskCheckpoint identifies the current or most recent assignment. The outcome
// is written once, with the recoverable session state, when execution ends.
type TaskCheckpoint struct {
	ID      string                 `json:"id"`
	Outcome *TaskOutcomeCheckpoint `json:"outcome,omitempty"`
}

// TaskOutcomeCheckpoint retains the reason an assignment ended. Successful
// answers remain in the conversation history.
type TaskOutcomeCheckpoint struct {
	Error string `json:"error,omitempty"`
	Code  string `json:"code,omitempty"`
}

// InterruptTask records an assignment left running by a previous process.
func (a *AgentCheckpoint) InterruptTask() bool {
	if a.State != AgentRunning || a.Task == nil || a.Task.Outcome != nil {
		return false
	}
	a.State = AgentIdle
	a.Task = checkpointTask(TaskReceipt{TaskID: a.Task.ID, Err: ErrTaskInterrupted})
	return true
}

func checkpointTask(receipt TaskReceipt) *TaskCheckpoint {
	outcome := &TaskOutcomeCheckpoint{}
	if receipt.Err != nil && !errors.Is(receipt.Err, ErrResultUnavailable) {
		outcome.Error = receipt.Err.Error()
		outcome.Code = taskErrorCode(receipt.Err)
	}
	return &TaskCheckpoint{ID: receipt.TaskID, Outcome: outcome}
}

func taskErrorCode(err error) string {
	if errors.Is(err, ErrCheckpoint) {
		return "runtime_error"
	}
	for _, reason := range taskErrorCodes {
		if errors.Is(err, reason.err) {
			return reason.code
		}
	}
	return "runtime_error"
}

var taskErrorCodes = []struct {
	code string
	err  error
}{
	{"interrupted", ErrTaskInterrupted},
	{"canceled", context.Canceled},
	{"model_call_limit", ErrModelCallLimit},
	{"output_limit", ErrOutputLimit},
	{"refusal", ErrRefusal},
	{"blocked", ErrBlocked},
}

func (outcome TaskOutcomeCheckpoint) restoreError() (error, bool) {
	if outcome.Code == "" && outcome.Error == "" {
		return ErrResultUnavailable, true
	}
	if outcome.Error == "" {
		return nil, false
	}
	if outcome.Code == "runtime_error" {
		return savedTaskError{outcome.Error, ErrAgentFailed}, true
	}
	for _, reason := range taskErrorCodes {
		if reason.code == outcome.Code {
			return savedTaskError{outcome.Error, reason.err}, true
		}
	}
	return nil, false
}

type savedTaskError struct {
	message string
	cause   error
}

func (err savedTaskError) Error() string { return err.message }
func (err savedTaskError) Unwrap() error { return err.cause }

// ValidateDefinitionPath checks the saved declaration reference.
func (a AgentCheckpoint) ValidateDefinitionPath() error {
	if a.DefinitionPath == nil || a.ParentID == "" && len(a.DefinitionPath) != 0 {
		return fmt.Errorf("saved agent %q has an invalid definition path", a.ID)
	}
	for _, name := range a.DefinitionPath {
		if strings.TrimSpace(name) == "" {
			return fmt.Errorf("saved agent %q has an invalid definition path", a.ID)
		}
	}
	return nil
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
	agent := a.boundCheckpointLocked(a.configuration.baseline)
	return a.runtime.commitCheckpoint(Checkpoint{Agent: &agent})
}

func (a *Session) agentCheckpointLocked() AgentCheckpoint {
	return a.agentMetadataLocked(a.configuration.baseline)
}

func (a *Session) agentMetadataLocked(definition *preparedDefinition) AgentCheckpoint {
	state, task := a.checkpointStateLocked()
	var modelID string
	if definition.parameters.Model != nil {
		modelID = definition.parameters.Model.ModelID()
	}
	loaded := make([]LoadedToolCheckpoint, 0, len(a.configuration.loadedTools))
	for _, name := range slices.Sorted(maps.Keys(a.configuration.loadedTools)) {
		if a.configuration.loadedTools[name] && sameDeferredTool(a.configuration.baseline, definition, name) {
			loaded = append(loaded, LoadedToolCheckpoint{Name: name, Fingerprint: definition.deferredFingerprints[name]})
		}
	}
	return AgentCheckpoint{
		ID: a.id, ParentID: a.parentID, DefinitionPath: append([]string{}, a.configuration.path...), Name: definition.name, Description: definition.description,
		Model: modelID, State: state, Task: task, ResumeOnChildReply: *definition.parameters.ResumeOnChildReply,
		InitialInstruction: a.instruction, LoadedTools: loaded,
		ToolExposureVersions: maps.Clone(a.configuration.toolExposureVersions),
		ToolSessionBindings:  maps.Clone(a.configuration.toolSessionBindings),
		RuntimeCatalog:       catalogFacts(a.agentContext.catalog), RuntimeRevision: a.agentContext.revision, RuntimeSeeded: a.agentContext.seeded,
	}
}

func (a *Session) checkpointStateLocked() (AgentState, *TaskCheckpoint) {
	state := a.baseStateLocked()
	switch {
	case !state.live(), state == AgentRetiring, state == AgentFinishingTask, state == AgentFailed && a.activeTask != nil:
		// Preserve the last recoverable state while the session is winding down.
		return "", nil
	case state == AgentStopping:
		state = AgentRunning
	}
	return state, a.taskCheckpointLocked()
}

func (a *Session) taskCheckpointLocked() *TaskCheckpoint {
	if task := a.activeTask; task != nil {
		return &TaskCheckpoint{ID: task.id}
	}
	if task := a.finishedTask; task != nil {
		return checkpointTask(task.receipt)
	}
	return nil
}

func (a *Session) boundCheckpointLocked(d *preparedDefinition) AgentCheckpoint {
	agent := a.agentMetadataLocked(d)
	agent.DefinitionDigest = d.checkpointDigest()
	agent.Binding = slices.Clone(d.checkpointBinding)
	return agent
}

func (a *Session) creationCheckpointLocked() AgentCheckpoint {
	checkpoint := a.boundCheckpointLocked(a.configuration.baseline)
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
		if len(a.configuration.loadedTools) > 0 {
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
	definition := *a.configuration.baseline
	definition.parameters.ResumeOnChildReply = new(saved.ResumeOnChildReply)
	if saved.Name != definition.name || saved.Description != definition.description || definition.parameters.Model.ModelID() != saved.Model ||
		(saved.DefinitionDigest != "" && saved.DefinitionDigest != definition.checkpointDigest()) {
		return fmt.Errorf("agent %q no longer matches its saved definition", saved.ID)
	}
	a.configuration.baseline = &definition
	bindings, _, err := providerbinding.BindToolSession(maps.Clone(saved.ToolSessionBindings), a.configuration.baseline.toolBinding)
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
	switch saved.State {
	case AgentUnassigned, AgentIdle, AgentRunning, AgentStopped, AgentFailed:
	default:
		return fmt.Errorf("agent %q has an invalid saved state %q", saved.ID, saved.State)
	}
	saved.InterruptTask()
	a.setStateLocked(saved.State)
	if saved.RuntimeCatalog != nil || saved.RuntimeSeeded {
		a.agentContext.catalog = make(map[string]RuntimeCatalogFact, len(saved.RuntimeCatalog))
		a.agentContext.channels = make(map[string]RuntimeCatalogFact)
		for _, fact := range saved.RuntimeCatalog {
			a.agentContext.catalog[fact.Key] = fact
			if runtime.InSection(fact.Key, runtime.ChannelsSection) {
				a.agentContext.channels[fact.Key] = fact
			}
		}
	}
	a.agentContext.revision, a.agentContext.seeded = saved.RuntimeRevision, saved.RuntimeSeeded
	a.workQueue.awaitAssignment = true
	a.instruction = saved.InitialInstruction
	if err := a.restoreTask(saved); err != nil {
		return err
	}
	a.configuration.toolExposureVersions = maps.Clone(saved.ToolExposureVersions)
	a.configuration.toolSessionBindings = bindings
	if len(saved.LoadedTools) > 0 {
		a.configuration.loadedTools = make(map[string]bool, len(saved.LoadedTools))
		for _, entry := range saved.LoadedTools {
			if a.configuration.baseline.deferredNames[entry.Name] && a.configuration.baseline.selected.Tools[entry.Name] && entry.Fingerprint == a.configuration.baseline.deferredFingerprints[entry.Name] {
				a.configuration.loadedTools[entry.Name] = true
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
		if entry.State == AgentDeleted {
			continue
		}
		if parent == nil {
			return fmt.Errorf("missing active parent %q for %q", entry.ParentID, entry.ID)
		}
		child := newNode(s, parent.id, entry.ID, parent.lifecycle.Context)
		child.configuration.path = slices.Clone(entry.DefinitionPath)
		if err := child.restoreDefinition(entry, resolve); err != nil {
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

func (a *Session) restoreDefinition(entry AgentCheckpoint, resolve func(context.Context, AgentCheckpoint) (*Agent, error)) error {
	if resolve != nil && len(entry.Binding) > 0 {
		recipe, err := resolve(a.lifecycle.Context, entry)
		if err != nil {
			return fmt.Errorf("saved agent %q: %w", entry.ID, err)
		}
		if recipe == nil {
			return fmt.Errorf("saved agent %q has no resolved definition", entry.ID)
		}
		owned := *recipe
		owned.CheckpointBinding = slices.Clone(entry.Binding)
		definition, err := prepareDefinitions(a.lifecycle.Context, &owned, a.runtime.policy)
		if err != nil {
			return err
		}
		a.configuration.baseline = definition
	} else {
		definition := a.runtime.root.configuration.baseline
		for _, name := range entry.DefinitionPath {
			idx := slices.IndexFunc(definition.catalogSubagents, func(d *preparedDefinition) bool { return d.name == name })
			if idx < 0 {
				return fmt.Errorf("saved agent %q: definition path %q is unavailable", entry.ID, entry.DefinitionPath)
			}
			definition = definition.catalogSubagents[idx]
		}
		a.configuration.baseline = definition
	}
	return a.initializeResources(a.lifecycle.Context)
}

// restoreTask recreates a completed receipt for the most recent assignment.
func (a *Session) restoreTask(saved AgentCheckpoint) error {
	if saved.Task == nil && (saved.State == AgentUnassigned || saved.State == AgentFailed) {
		return nil
	}
	invalid := func() error {
		return fmt.Errorf("agent %q has an invalid task checkpoint for state %q", saved.ID, saved.State)
	}
	if saved.Task == nil || saved.Task.Outcome == nil || !checkpoint.ValidIdentity(saved.Task.ID) ||
		saved.State == AgentUnassigned || saved.State == AgentRunning {
		return invalid()
	}
	err, valid := saved.Task.Outcome.restoreError()
	if !valid {
		return invalid()
	}
	task := &sessionTask{
		id: saved.Task.ID, done: make(chan struct{}),
		receipt: TaskReceipt{TaskID: saved.Task.ID, Err: err},
		info:    work.Info{ID: a.id, Kind: work.AgentKind, Name: a.configuration.baseline.name, AgentID: a.id, InvokedByAgentID: a.parentID},
	}
	close(task.done)
	a.finishedTask = task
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
			agent.backgroundToolRuns = append(agent.backgroundToolRuns, run)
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
