package yaml

import (
	"context"
	"encoding/json"
	"fmt"
	agentrecipe "github.com/tfukaza/zenloop/sdk/recipe"
	"maps"
	"slices"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/code/api"
	"github.com/tfukaza/zenloop/code/internal/credentialstatus"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/credential"
)

// InspectProject projects declared settings without loading skills or connecting clients.
func InspectProject(ctx context.Context, workingDir string, inspect func(context.Context, string) (credential.KeychainState, error), placements ...*ToolContainer) (api.ProjectSettings, error) {
	if ctx == nil {
		return api.ProjectSettings{}, fmt.Errorf("context is required")
	}
	var placement *ToolContainer
	if len(placements) > 0 {
		placement = placements[0]
	}
	files, err := openWorkspace(workingDir, placement != nil)
	if err != nil {
		return api.ProjectSettings{}, err
	}
	defer files.Close()
	doc, err := loadDeclarations(ctx, files, newDefinitionCatalog(files))
	if err != nil {
		return api.ProjectSettings{}, err
	}
	resolved, err := projectableAgents(doc, agentrecipe.AgentConfigUpdate{})
	if err != nil {
		return api.ProjectSettings{}, err
	}
	result := api.ProjectSettings{
		ToolPlacement:          placement.Placement(),
		Models:                 []api.ModelChoice{},
		IdleHibernateAfter:     doc.Session.IdleHibernateAfter.String(),
		DisableIdleWakeup:      doc.Session.Delivery.DisableIdleWakeup,
		MaxPendingOperations:   doc.Session.QueueLimits.MaxPending,
		MaxPendingBytes:        doc.Session.QueueLimits.MaxBytes,
		OperationBatchSize:     doc.Session.QueueLimits.BatchSize,
		MaxBackgroundTools:     doc.Session.WorkLimits.MaxBackgroundTools,
		MaxActiveSubagentTasks: doc.Session.WorkLimits.MaxSubagentTasks,
	}
	if placement != nil {
		doc.Clients = placement.clients
	}
	clients := settingsClients(doc.Clients)
	appendModel := func(definition string, effective code.AgentConfig) {
		if effective.Model.ID != "" {
			result.Models = append(result.Models, modelChoice(definition, effective.Model, clients))
		}
	}
	appendModel("defaults", resolved.Defaults)
	appendModel("root", resolved.Root)
	for _, name := range slices.Sorted(maps.Keys(resolved.Children)) {
		appendModel("agent:"+name, resolved.Children[name])
	}
	result.Credentials, err = credentialstatus.Project(ctx, clients, inspect, false)
	return result, err
}

// InspectAgent projects one committed recipe without opening workspace resources.
func InspectAgent(sessionID string, agent sdk.AgentCheckpoint) (api.AgentSettings, error) {
	var saved recipe
	if err := json.Unmarshal(agent.Binding, &saved); err != nil {
		return api.AgentSettings{}, fmt.Errorf("decode committed binding: %w", err)
	}
	doc, overrides, err := recipeDeclarations(saved)
	if err != nil {
		return api.AgentSettings{}, fmt.Errorf("decode committed settings: %w", err)
	}
	resolved, err := projectableAgents(doc, overrides)
	if err != nil {
		return api.AgentSettings{}, err
	}
	effective := resolved.Root
	if agent.ParentID != "" && !agent.ForkRootBinding {
		var ok bool
		effective, ok = resolved.Children[agent.Name]
		if !ok {
			return api.AgentSettings{}, fmt.Errorf("saved agent definition %q is unavailable", agent.Name)
		}
	}
	if saved.ToolPlacement.Mode == "" {
		saved.ToolPlacement.Mode = "host"
	}
	selected := modelChoice("", effective.Model, settingsClients(doc.Clients))
	return api.AgentSettings{
		ToolPlacement: saved.ToolPlacement, SessionID: sessionID, AgentID: agent.ID, Model: agent.Model,
		Client: selected.Client, Provider: selected.Provider,
		Images: effective.Images, MaxOutputTokens: effective.Model.MaxOutputTokens,
		MaxModelCalls: effective.Limits.MaxModelCalls, MaxConcurrentTools: effective.Limits.MaxConcurrentTools,
		ModelTimeout: effective.Limits.ModelTimeout.String(), ToolTimeout: effective.Limits.ToolTimeout.String(),
		Pinned: saved.Source.Pinned,
	}, nil
}

// Settings projection resolves only fields that can appear in the metadata.
func projectableAgents(doc code.Config, overrides agentrecipe.AgentConfigUpdate) (code.AgentSettings, error) {
	project := func(update agentrecipe.AgentConfigUpdate) agentrecipe.AgentConfigUpdate {
		return agentrecipe.AgentConfigUpdate{
			Images: update.Images, Limits: update.Limits,
			Model: agentrecipe.ModelOverrides{ID: update.Model.ID, Client: update.Model.Client, MaxOutputTokens: update.Model.MaxOutputTokens},
		}
	}
	doc.Defaults, doc.Root = project(doc.Defaults), project(doc.Root)
	children := make(map[string]agentrecipe.AgentConfigUpdate, len(doc.Agents))
	for name, update := range doc.Agents {
		children[name] = project(update)
	}
	doc.Agents = children
	return doc.ResolveAgents(project(overrides))
}

func settingsClients(clients map[string]code.ClientDefinition) map[string]code.ClientDefinition {
	if clients == nil {
		return code.DefaultClientDefinitions()
	}
	return clients
}

func modelChoice(definition string, m code.ModelDefinition, clients map[string]code.ClientDefinition) api.ModelChoice {
	client := m.Client
	if client == "" && len(clients) == 1 {
		for name := range clients {
			client = name
		}
	}
	return api.ModelChoice{Definition: definition, Model: m.ID, Client: client, Provider: clients[client].Provider}
}
