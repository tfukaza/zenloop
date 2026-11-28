package yaml

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/sdk"
)

type captureRecipe func(code.Config) (json.RawMessage, error)

func bindReloadCallbacks(root *sdk.Agent, cfg SessionConfig, session code.SessionSettings, mcp code.MCPConfig, binding json.RawMessage, capture captureRecipe, source definitionSource) {
	seen := map[*sdk.Agent]bool{}
	var visit func(*sdk.Agent, bool)
	visit = func(a *sdk.Agent, isRoot bool) {
		if a == nil || seen[a] || slices.Contains(cfg.Subagents, a) {
			return
		}
		seen[a] = true
		a.CheckpointBinding = binding
		if source.Pinned {
			a.Callbacks.ReloadConfig = nil
		} else if isRoot || a.CatalogKey != "" {
			name := a.Name
			a.Callbacks.ReloadConfig = func(ctx context.Context, current *sdk.Agent) (sdk.AgentUpdate, error) {
				return reloadAgent(ctx, cfg, current, name, isRoot, session, mcp, capture, source)
			}
		}
		for _, child := range a.Subagents {
			visit(child, false)
		}
	}
	visit(root, true)
}

func reloadAgent(ctx context.Context, cfg SessionConfig, current *sdk.Agent, name string, isRoot bool, session code.SessionSettings, mcp code.MCPConfig, capture captureRecipe, source definitionSource) (sdk.AgentUpdate, error) {
	files, err := openWorkspace(cfg.WorkingDir, cfg.RootedWorkspace)
	if err != nil {
		return sdk.AgentUpdate{}, err
	}
	defer files.Close()
	document, err := load(ctx, files)
	if err != nil {
		return sdk.AgentUpdate{}, err
	}
	if _, err := selectRoot(ctx, files, &document, source); err != nil {
		return sdk.AgentUpdate{}, err
	}
	document.Session, document.MCP = session, mcp
	retained, err := code.RetainClients(current.Clients, cfg.Clients, document.Clients)
	if err != nil {
		return sdk.AgentUpdate{}, err
	}
	var binding json.RawMessage
	if capture != nil {
		binding, err = capture(document)
		if err != nil {
			return sdk.AgentUpdate{}, err
		}
	}
	setup, err := bindDocument(ctx, cfg, document, retained)
	if err != nil {
		return sdk.AgentUpdate{}, err
	}
	bindReloadCallbacks(setup.Root, cfg, session, mcp, binding, capture, source)
	target := setup.Root
	if !isRoot {
		target, err = namedDefinition(setup.Root, name, cfg.Subagents)
		if err != nil {
			return sdk.AgentUpdate{}, err
		}
	}
	p := target.Parameters
	return sdk.AgentUpdate{SourcePath: &target.SourcePath, SourceTarget: &target.SourceTarget, HostInputs: &target.HostInputs, CheckpointBinding: binding, Name: &target.Name, Description: &target.Description, Policy: &target.Policy, Capabilities: target.Capabilities, OutputSchema: &target.OutputSchema, Parameters: sdk.AgentParametersUpdate{Images: &p.Images, Model: &p.Model, SystemPrompt: &p.SystemPrompt, DeleteOnTaskEnd: &p.DeleteOnTaskEnd, MaxModelCalls: &p.MaxModelCalls, MaxConcurrentTools: &p.MaxConcurrentTools, ModelTimeout: &p.ModelTimeout, ToolTimeout: &p.ToolTimeout, SubagentLifetime: &p.SubagentLifetime}, Tools: &target.Tools, DeferredTools: &target.DeferredTools, Skills: &target.Skills, Subagents: &target.Subagents, Callbacks: sdk.AgentCallbacksUpdate{ManageContext: &target.Callbacks.ManageContext}}, nil
}

func namedDefinition(root *sdk.Agent, name string, hostAgents []*sdk.Agent) (*sdk.Agent, error) {
	for _, def := range root.Subagents {
		if def.Name == name && !slices.Contains(hostAgents, def) {
			return def, nil
		}
	}
	return nil, fmt.Errorf("source agent %q no longer exists", name)
}
