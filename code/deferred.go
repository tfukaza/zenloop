package code

import (
	"fmt"
	agentrecipe "github.com/tfukaza/zenloop/sdk/recipe"
	"maps"
	"slices"
	"strings"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/builtin"
)

// patchToolSelections retains the registered catalog while changing permission
// selections and immediate/deferred classification in one SDK update.
func patchToolSelections(current *sdk.Agent, selected map[string]bool, patch agentrecipe.AgentConfigUpdate, update *sdk.AgentUpdate) error {
	catalog := append(slices.Clone(current.Tools), current.DeferredTools...)
	registered := make(map[string]bool, len(catalog))
	deferred := make(map[string]bool, len(current.DeferredTools))
	for _, t := range catalog {
		registered[t.Definition().Name] = true
	}
	for _, t := range current.DeferredTools {
		deferred[t.Definition().Name] = true
	}
	choose := func(tools []tool.Tool, replacement *[]string) ([]string, error) {
		var names []string
		if replacement == nil {
			for _, t := range tools {
				if selected[t.Definition().Name] {
					names = append(names, t.Definition().Name)
				}
			}
		} else {
			names = slices.Clone(*replacement)
		}
		seen := map[string]bool{}
		for _, name := range names {
			if strings.TrimSpace(name) == "" || seen[name] {
				return nil, fmt.Errorf("tool selections must be nonblank and unique: %q", name)
			}
			if !registered[name] {
				return nil, fmt.Errorf("unknown capability %q", name)
			}
			seen[name] = true
		}
		return names, nil
	}
	immediateNames, err := choose(current.Tools, patch.Tools)
	if err != nil {
		return err
	}
	deferredNames, err := choose(current.DeferredTools, patch.DeferredTools)
	if err != nil {
		return err
	}
	next := maps.Clone(selected)
	if next == nil {
		next = map[string]bool{}
	}
	for name := range registered {
		next[name] = false
	}
	for _, name := range immediateNames {
		next[name] = true
		deferred[name] = false
	}
	for _, name := range deferredNames {
		if slices.Contains(immediateNames, name) {
			return fmt.Errorf("tool %q cannot be immediate and deferred", name)
		}
		next[name] = true
		deferred[name] = true
	}
	var immediateTools, deferredTools []tool.Tool
	for _, t := range catalog {
		if _, ok := tool.Implementation(t).(defaultViewImage); ok {
			replacement, err := tool.Rebind(t, builtin.ViewImage{})
			if err != nil {
				return err
			}
			t = replacement
		}
		if deferred[t.Definition().Name] {
			deferredTools = append(deferredTools, t)
		} else {
			immediateTools = append(immediateTools, t)
		}
	}
	if len(deferredTools) == 0 {
		if !registered["search_tools"] {
			delete(next, "search_tools")
		}
		if !registered["load_tools"] {
			delete(next, "load_tools")
		}
	}
	// Explicit capability overrides win over name-list selections.
	maps.Copy(next, patch.Capabilities.Tools)
	update.Tools = &immediateTools
	update.DeferredTools = &deferredTools
	update.Capabilities.Tools = next
	return nil
}
