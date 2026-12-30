package sdk

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/work"
)

func validCheckpointIdentity(id string) bool {
	return filepath.IsLocal(id) && filepath.Base(id) == id && !strings.ContainsAny(id, "\\") && len(id) <= messaging.MaxAgentIDBytes
}

func (a *Session) restoreCheckpoint(saved AgentCheckpoint) error {
	if saved.Name != a.name || saved.Description != a.description || a.parameters.Model.ModelID() != saved.Model ||
		(saved.DefinitionDigest != "" && saved.DefinitionDigest != a.preparedDefinition.checkpointDigest()) {
		return fmt.Errorf("agent %q no longer matches its saved definition", saved.ID)
	}
	bindings, _, err := bindToolSession(maps.Clone(saved.ToolSessionBindings), a.preparedDefinition.toolBinding)
	if err != nil {
		return err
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
	if saved.RuntimeCatalog != nil || saved.RuntimeSeeded {
		a.runtimeCatalog = make(map[string]RuntimeCatalogFact, len(saved.RuntimeCatalog))
		a.runtimeChannels = make(map[string]RuntimeCatalogFact)
		for _, fact := range saved.RuntimeCatalog {
			a.runtimeCatalog[fact.Key] = fact
			if runtimeKeyInSection(fact.Key, runtimeChannelsSection) {
				a.runtimeChannels[fact.Key] = fact
			}
		}
	}
	a.runtimeRevision, a.runtimeSeeded = saved.RuntimeRevision, saved.RuntimeSeeded
	a.awaitAssignment = true
	a.started = saved.Started
	a.forked, a.forkRootBinding = saved.Forked, saved.ForkRootBinding
	a.initialInstruction = saved.InitialInstruction
	a.failed = saved.Status == AgentFailed
	a.suppressResume = saved.Status == AgentStopped
	a.toolExposureVersions = maps.Clone(saved.ToolExposureVersions)
	a.toolSessionBindings = bindings
	if len(saved.LoadedTools) > 0 {
		a.loadedTools = make(map[string]bool, len(saved.LoadedTools))
		for _, entry := range saved.LoadedTools {
			if a.deferredNames[entry.Name] && a.selected.Tools[entry.Name] && entry.Fingerprint == a.deferredFingerprints[entry.Name] {
				a.loadedTools[entry.Name] = true
			}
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
		child := newNode(s, parent.id, entry.ID, ctx, cancel)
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
		definition, err := prepareDefinitions(a.ctx, &owned, a.session.policy)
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

func (s *sessionRuntime) restoreOutcomes(saved RestoreState) {
	for _, entry := range saved.Tasks {
		err := savedError(entry.Error)
		if entry.Info.Status == work.Running {
			entry.Info.Status, err = work.Interrupted, errors.New("task interrupted by shutdown")
		}
		task := &Task{id: entry.Info.ID, agentID: entry.Info.AgentID, sessionID: s.id,
			info: entry.Info, result: entry.Result.clone(), err: err,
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

func savedError(message string) error {
	if message == "" {
		return nil
	}
	return errors.New(message)
}
