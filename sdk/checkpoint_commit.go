package sdk

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/capability"
	"github.com/tfukaza/zenloop/sdk/model"
)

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

func (a *Session) commitAgentLocked() error {
	if a.session.checkpoint == nil {
		return nil
	}
	agent := a.boundCheckpointLocked(a.preparedDefinition)
	return a.session.commitCheckpoint(Checkpoint{Agent: &agent})
}

func (a *Session) agentCheckpointLocked() AgentCheckpoint {
	return a.agentMetadataLocked(a.preparedDefinition)
}

func (a *Session) agentMetadataLocked(definition *preparedDefinition) AgentCheckpoint {
	status, taskID := a.agentStatusLocked()
	var modelID string
	if definition.parameters.Model != nil {
		modelID = definition.parameters.Model.ModelID()
	}
	loaded := make([]LoadedToolCheckpoint, 0, len(a.loadedTools))
	for _, name := range slices.Sorted(maps.Keys(a.loadedTools)) {
		if a.loadedTools[name] && sameDeferredTool(a.preparedDefinition, definition, name) {
			loaded = append(loaded, LoadedToolCheckpoint{Name: name, Fingerprint: definition.deferredFingerprints[name]})
		}
	}
	return AgentCheckpoint{
		ID: a.id, ParentID: a.parentID, Forked: a.forked, ForkRootBinding: a.forkRootBinding, Name: definition.name, Description: definition.description,
		Model: modelID, Status: status, ActiveTaskID: taskID,
		Started: a.started, InitialInstruction: a.initialInstruction, LoadedTools: loaded,
		ToolExposureVersions: maps.Clone(a.toolExposureVersions),
		ToolSessionBindings:  maps.Clone(a.toolSessionBindings),
		RuntimeCatalog:       catalogFacts(a.runtimeCatalog), RuntimeRevision: a.runtimeRevision, RuntimeSeeded: a.runtimeSeeded,
	}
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

func operationCheckpoint(agentID string, p pendingOperation, taskID string, status OperationStatus, err error) *OperationCheckpoint {
	if !p.operation.Checkpoint {
		return nil
	}
	record := &OperationCheckpoint{ID: p.handle.id, AgentID: agentID, TaskID: taskID, Status: status, Urgency: p.operation.Urgency}
	record.Input = *p.operation.Input
	record.Input.Content = slices.Clone(record.Input.Content)
	if err != nil {
		record.Error = err.Error()
	}
	return record
}

func (s *sessionRuntime) commitOperation(agentID string, p pendingOperation, taskID string, status OperationStatus, err error) error {
	if s.checkpoint == nil {
		return nil
	}
	if operation := operationCheckpoint(agentID, p, taskID, status, err); operation != nil {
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
