package sdk

import "github.com/tfukaza/zenloop/sdk/tool"

// AgentTool binds a trusted tool to the invoking runtime agent before a turn.
// BindAgent must return an independent binding without mutating the shared recipe.
// The SDK retains the registered schema and execution policy. Such tools can use
// Session.Submit but must not wait for operations queued on their own active agent.
type AgentTool interface {
	tool.Tool
	BindAgent(*Session) tool.Tool
}

func findAgentTool(t tool.Tool) (AgentTool, bool) {
	t = tool.Implementation(t)
	binder, ok := t.(AgentTool)
	return binder, ok
}

func (a *Session) bindAgentTools(recipe *Agent) (bool, error) {
	changed := false
	for _, list := range []*[]tool.Tool{&recipe.Tools, &recipe.DeferredTools} {
		for i, original := range *list {
			binder, ok := findAgentTool(original)
			if !ok {
				continue
			}
			bound, err := tool.Rebind(original, binder.BindAgent(a))
			if err != nil {
				return false, err
			}
			(*list)[i] = bound
			changed = true
		}
	}
	return changed, nil
}

func (a *Session) turnDefinition(d *preparedDefinition) (*preparedDefinition, error) {
	a.mu.Lock()
	if a.turnBase == d {
		prepared := a.turnPrepared
		a.mu.Unlock()
		return prepared, nil
	}
	a.mu.Unlock()
	recipe := d.catalogDefinition()
	recipe.discoveryAgent = a
	bound, err := a.bindAgentTools(recipe)
	bound = bound || len(recipe.DeferredTools) > 0
	if err != nil {
		return nil, err
	}
	if len(d.subagents) == 0 && !bound {
		a.mu.Lock()
		a.turnBase, a.turnPrepared = d, d
		a.mu.Unlock()
		return d, nil
	}
	if len(d.subagents) > 0 && d.selected.Tools["spawn_agent"] {
		recipe.Tools = append(recipe.Tools, a.spawnTool(d))
	}
	if len(d.subagents) == 0 || !d.selected.Tools["spawn_agent"] {
		delete(recipe.Capabilities.Tools, "spawn_agent")
	}
	recipe.Subagents = nil
	next, err := prepareDefinitionWithPolicy(*recipe, d.ceiling)
	if err != nil {
		return nil, err
	}
	next.resources = d.resources
	next.subagents = d.subagents
	next.catalogSubagents = d.catalogSubagents
	a.mu.Lock()
	a.turnBase = d
	a.turnPrepared = next
	a.mu.Unlock()
	return next, nil
}
