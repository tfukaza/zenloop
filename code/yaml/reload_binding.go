package yaml

import (
	"context"
	"fmt"
	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

func bindReloadCallbacks(root *sdk.Agent, cfg SessionConfig) {
	seen := map[*sdk.Agent]bool{}
	var visit func(*sdk.Agent, bool)
	visit = func(a *sdk.Agent, isRoot bool) {
		if a == nil || seen[a] {
			return
		}
		seen[a] = true
		if isRoot || a.CatalogKey != "" {
			name := a.Name
			a.Callbacks.ReloadConfig = func(ctx context.Context, current *sdk.Agent) (sdk.AgentUpdate, error) {
				return reloadAgent(ctx, cfg, current, name, isRoot)
			}
		}
		for _, child := range a.Subagents {
			visit(child, false)
		}
	}
	visit(root, true)
}

func reloadAgent(ctx context.Context, cfg SessionConfig, current *sdk.Agent, name string, isRoot bool) (sdk.AgentUpdate, error) {
	files, err := workspace.Open(cfg.WorkingDir)
	if err != nil {
		return sdk.AgentUpdate{}, err
	}
	defer files.Close()
	document, err := load(ctx, files)
	if err != nil {
		return sdk.AgentUpdate{}, err
	}
	if !isRoot {
		found := false
		for key, entry := range document.Agents {
			if key == name {
				document.Root = entry
				document.Root.Name = &name
				found = true
				break
			}
		}
		if !found {
			return sdk.AgentUpdate{}, fmt.Errorf("source agent %q no longer exists", name)
		}
		cfg.RootOverrides = code.AgentConfigUpdate{}
		cfg.Model = nil
		cfg.Subagents = nil
	}
	retained, err := code.RetainClients(current.Clients, cfg.Clients, document.Clients)
	if err != nil {
		return sdk.AgentUpdate{}, err
	}
	loaded, err := bindDocument(ctx, cfg, document, files.WorkingDir(), retained)
	if err != nil {
		return sdk.AgentUpdate{}, err
	}
	target := loaded.Root

	p := target.Parameters
	return sdk.AgentUpdate{Name: &target.Name, Description: &target.Description, Policy: &target.Policy, Capabilities: target.Capabilities, OutputSchema: &target.OutputSchema, Parameters: sdk.AgentParametersUpdate{Model: &p.Model, SystemPrompt: &p.SystemPrompt, DeleteOnTaskEnd: &p.DeleteOnTaskEnd, MaxModelCalls: &p.MaxModelCalls, MaxConcurrentTools: &p.MaxConcurrentTools, ModelTimeout: &p.ModelTimeout, ToolTimeout: &p.ToolTimeout, SubagentLifetime: &p.SubagentLifetime}, Tools: &target.Tools, DeferredTools: &target.DeferredTools, Skills: &target.Skills, Subagents: &target.Subagents, Callbacks: sdk.AgentCallbacksUpdate{ManageContext: &target.Callbacks.ManageContext}}, nil
}
