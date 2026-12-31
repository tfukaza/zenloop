// Package sdk provides a small, headless agent loop. The core imports no vendor SDKs.
package sdk

import (
	"encoding/json"
	"io/fs"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/capability"
	"github.com/tfukaza/zenloop/sdk/internal/identity"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/tool"
)

// Agent is a reusable recipe. Assemble it before session construction.
// NewSession validates and snapshots the reachable definition graph, including
// cycles and shared references. Do not mutate definitions during construction.
// Use Update to reconfigure a runtime agent; edits to source recipes have no effect.
// Model and tool implementations and callback captures remain application-owned
// and shared.
type Agent struct {
	discoveryAgent *Session
	// Clients is an immutable registry; nil children inherit their parent registry.
	Clients *model.ClientSet `json:"-"`

	Policy       capability.Policy
	Capabilities capability.Update
	Name         string
	Description  string
	// CatalogKey is an opaque content identity assigned by a catalog loader.
	// Empty identifies a host-owned recipe that catalog refresh must preserve.
	CatalogKey string
	// SourcePath names the trusted on-disk source of this definition.
	SourcePath string
	// SourceTarget is the canonical file recorded by the trusted loader.
	SourceTarget string
	// HostInputs names additional trusted definition inputs reserved from tools.
	HostInputs []string
	// CheckpointBinding is the host's owned, credential-free declarative recipe.
	CheckpointBinding json.RawMessage
	// OutputSchema requires completion through submit_result. Nil selects text
	// output; nonnil schemas must have an object root. Construction snapshots it.
	OutputSchema map[string]any
	Parameters   agentctx.AgentParameters
	Tools        []tool.Tool
	// DeferredTools registers tools for on-demand exposure.
	DeferredTools []DeferredTool
	// MCPServers attaches complete or allowlisted server catalogs for the session.
	MCPServers []MCPServer `json:"-"`
	// ToolNamespaces groups ordinary tools for discovery by canonical name.
	ToolNamespaces []model.ToolNamespace
	// Docs supplies immutable documentation files merged with the host-selected documentation root.
	Docs      fs.FS
	Skills    []skill.Definition
	Callbacks AgentCallbacks
	Subagents []*Agent
}

func newAgent(s *sessionRuntime, setup *Agent, id string) (*Session, error) {
	definition, err := prepareDefinitions(s.ctx, setup, s.policy)
	if err != nil {
		return nil, &ConfigError{err}
	}
	if id == "" {
		id, err = s.NewID(s.ctx, identity.AgentPrefix(definition.name))
		if err != nil {
			return nil, err
		}
	}
	a := newNode(s, "", id, s.ctx)
	a.configuration.baseline, a.configuration.toolSessionBindings = definition, initialToolSessionBindings(definition)
	definition.resources, err = a.resourceCatalog(a.lifecycle.Context, definition)
	if err != nil {
		a.lifecycle.Cancel()
		return nil, err
	}
	s.reserveDefinitionPaths(definition)
	a.agentContext.catalog = a.definitionFacts(definition, nil)
	return a, nil
}

// Name returns the currently configured baseline name.
func (a *Session) Name() string { return a.baselineDefinition().name }

// Description returns the currently configured baseline delegation description.
func (a *Session) Description() string { return a.baselineDefinition().description }

// Parameters returns resolved baseline settings. A turn may override them through
// Configure. The model implementation remains shared.
func (a *Session) Parameters() agentctx.AgentParameters {
	return a.baselineDefinition().parameters.Clone()
}

// Subagents returns independently owned direct-child metadata in declaration
// order. Definitions are not runtime instances, and recursive edges are not expanded.
func (a *Session) Subagents() []agentctx.SubagentInfo { return subagentInfos(a.baselineDefinition()) }

func subagentInfos(d *preparedDefinition) []agentctx.SubagentInfo {
	if len(d.subagents) == 0 {
		return nil
	}
	infos := make([]agentctx.SubagentInfo, len(d.subagents))
	for i, child := range d.subagents {
		infos[i] = agentctx.SubagentInfo{Name: child.name, Description: child.description}
	}
	return infos
}

// Clients returns the session agent's immutable provider client registry.
func (a *Session) Clients() *model.ClientSet { return a.baselineDefinition().clients }

// Definition returns an independently owned reusable recipe, including registered
// disabled capabilities and effective selections, preserving cycles.
// Mutating the returned recipe does not reconfigure this agent.
func (a *Session) Definition() *Agent {
	return a.baselineDefinition().snapshotDefinition(true, true)
}

// EffectiveDefinition returns only enabled capabilities for inspection.
// Use Definition when a reusable recipe is required.
func (a *Session) EffectiveDefinition() *Agent { return a.baselineDefinition().definition() }

// Capabilities returns independently owned effective selections, including false
// entries for registered capabilities that are disabled or forbidden.
func (a *Session) Capabilities() capability.Update {
	d := a.baselineDefinition()
	return d.selected.Clone()
}

func (a *Session) baselineDefinition() *preparedDefinition {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.configuration.baseline
}

func (a *Session) callbackAgentContext() *agentctx.Agent {
	return a.agentMetadataSnapshot(a.baselineDefinition())
}

func (a *Session) agentMetadataSnapshot(d *preparedDefinition) *agentctx.Agent {
	return &agentctx.Agent{ClientSet: d.clients, ParentID: a.parentID, BackgroundWork: a.Background(), ID: a.id, Name: d.name, Description: d.description, Parameters: d.parameters.Clone(), Subagents: subagentInfos(d), Session: &agentctx.Session{ID: a.runtime.id, WorkingDir: a.WorkingDir()}}
}

// DeferredToolMode controls startup visibility during ZenLoop-managed discovery.
type DeferredToolMode string

const (
	// DeferredToolHidden omits the tool from the startup prompt.
	DeferredToolHidden DeferredToolMode = "hidden"
	// DeferredToolSuggested adds the tool name and a short description at startup.
	DeferredToolSuggested DeferredToolMode = "suggested"
)

// DeferredTool registers a tool for on-demand loading. An empty Mode is hidden.
type DeferredTool struct {
	Tool tool.Tool
	Mode DeferredToolMode
}

func deferredImplementations(entries []DeferredTool) []tool.Tool {
	tools := make([]tool.Tool, 0, len(entries))
	for _, entry := range entries {
		tools = append(tools, entry.Tool)
	}
	return tools
}

func (a *Agent) toolSlots() []*tool.Tool {
	slots := make([]*tool.Tool, 0, len(a.Tools)+len(a.DeferredTools))
	for i := range a.Tools {
		slots = append(slots, &a.Tools[i])
	}
	for i := range a.DeferredTools {
		slots = append(slots, &a.DeferredTools[i].Tool)
	}
	for i := range a.MCPServers {
		server := &a.MCPServers[i]
		for j := range server.Tools {
			slots = append(slots, &server.Tools[j].Tool)
		}
		for j := range server.Helpers {
			slots = append(slots, &server.Helpers[j])
		}
	}
	return slots
}
