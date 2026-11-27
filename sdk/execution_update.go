package sdk

import (
	"fmt"
	"time"

	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/work"
)

// ToolExecutionUpdate patches one registered tool's scheduling policy.
// Omitted fields preserve the current policy, including for disabled tools.
type ToolExecutionUpdate struct {
	Mode     *tool.ExecutionMode
	Lifetime *work.Lifetime
	Timeout  *time.Duration
}

func applyExecutionUpdates(recipe *Agent, updates map[string]ToolExecutionUpdate) error {
	for name, patch := range updates {
		found := false
		for _, list := range []*[]tool.Tool{&recipe.Tools, &recipe.DeferredTools} {
			for i, t := range *list {
				if t.Definition().Name != name {
					continue
				}
				found = true
				options := tool.Execution(t)
				assign(&options.Mode, patch.Mode)
				assign(&options.Lifetime, patch.Lifetime)
				assign(&options.Timeout, patch.Timeout)
				next, err := tool.WithExecution(t, options)
				if err != nil {
					return err
				}
				(*list)[i] = next
				break
			}
		}
		if !found {
			return fmt.Errorf("unknown execution tool %q", name)
		}
	}
	return nil
}

func snapshotExecutionUpdates(input map[string]ToolExecutionUpdate) map[string]ToolExecutionUpdate {
	if input == nil {
		return nil
	}
	out := make(map[string]ToolExecutionUpdate, len(input))
	for name, v := range input {
		out[name] = ToolExecutionUpdate{Mode: copyPointer(v.Mode), Lifetime: copyPointer(v.Lifetime), Timeout: copyPointer(v.Timeout)}
	}
	return out
}
