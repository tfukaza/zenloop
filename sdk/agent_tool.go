package sdk

import (
	"github.com/tfukaza/zenloop/sdk/tool"
)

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
	for _, slot := range recipe.toolSlots() {
		original := *slot
		binder, ok := findAgentTool(original)
		if !ok {
			continue
		}
		bound, err := tool.Rebind(original, binder.BindAgent(a))
		if err != nil {
			return false, err
		}
		*slot = bound
		changed = true
	}
	return changed, nil
}
