// Package request prepares the model-facing request.
package request

import (
	"github.com/tfukaza/zenloop/sdk/internal/tools"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
)

// ToolDefinitions resolves the subset visible in a request and applies the
// provider's deferred exposure rules.
func ToolDefinitions(c tool.DescriptionContext, m model.Model, registered *tool.Registry, deferred, loaded map[string]bool, versions func() map[string]uint64) ([]model.ToolDefinition, error) {
	caps := model.ToolLoadingCapabilitiesOf(m)
	hosted := model.HostedDeferredSearch(m)
	local := !hosted
	var visible []tool.Tool
	for _, name := range registered.Names() {
		if name == tools.LoadName && caps.ClientSearch || (name == tools.LoadName || name == tools.SearchName) && !local {
			continue
		}
		if !deferred[name] || loaded[name] || caps.ClientSearch || hosted {
			t, _ := registered.Lookup(name)
			visible = append(visible, t)
		}
	}
	registry, err := tool.NewRegistry(visible)
	if err != nil {
		return nil, err
	}
	definitions, err := registry.ResolveDefinitions(c)
	if err != nil {
		return nil, err
	}
	exposureVersions := versions()
	for i, definition := range definitions {
		name := definition.Name()
		if deferred[name] && (caps.ClientSearch || hosted) {
			definitions[i] = definition.WithDeferred(true).WithExposureVersion(exposureVersions[name])
		}
		if name == tools.SearchName && caps.ClientSearch {
			in := definition.Input()
			in.Description = "Find and load permitted tools by name or capability. An exact tool name loads that tool."
			definitions[i], err = model.NewToolDefinition(in)
			if err != nil {
				return nil, err
			}
		}
	}
	return definitions, nil
}
