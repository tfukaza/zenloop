package compaction

import (
	"cmp"
	"slices"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/work"
)

type toolExposures struct {
	entries   []sdk.ToolExposure
	protected map[string]bool
}

func (e toolExposures) candidateCount() int {
	if e.protected == nil {
		return 0
	}
	return len(e.entries)
}

// foldToolExposures carries the latest declaration per name. It removes
// optional schema-only batches from native replay as complete units while
// leaving their readable conversation content available for the summary.
func foldToolExposures(window sdk.ContextWindow, keep []sdk.ContextMessage, protected map[sdk.MessageID]bool, active []work.Info, current func(sdk.ToolExposure) bool) (toolExposures, []sdk.ContextMessage, error) {
	cursor, err := window.UnitCursor()
	if err != nil {
		return toolExposures{}, nil, err
	}
	latest := make(map[string]sdk.ToolExposure)
	kept := make(map[sdk.MessageID]bool, len(keep))
	for _, entry := range keep {
		kept[entry.ID] = true
	}
	removed := make(map[sdk.MessageID]bool)
	keepNames := make(map[string]bool)
	for unit, ok := cursor.Prev(); ok; unit, ok = cursor.Prev() {
		exposures := unit.ToolExposures()
		for _, entry := range slices.Backward(exposures) {
			name := entry.Definition.Name()
			if _, found := latest[name]; !found && current(entry) {
				latest[name] = entry
			}
		}
		if !kept[unit.ID] {
			continue
		}
		if !protected[unit.ID] && schemaOnlyBatch(unit, len(exposures)) {
			for _, entry := range unit.Messages().All() {
				removed[entry.ID] = true
			}
			continue
		}
		for _, entry := range exposures {
			keepNames[entry.Definition.Name()] = true
		}
		for _, call := range unit.Messages().At(0).Message.ToolCalls().All() {
			keepNames[call.Name()] = true
		}
	}
	for _, entry := range window.ToolExposures() {
		name := entry.Definition.Name()
		if _, found := latest[name]; !found && current(entry) {
			latest[name] = entry
		}
	}
	for _, item := range active {
		if item.Kind == work.ToolKind && item.Status == work.Running {
			keepNames[item.Name] = true
		}
	}
	entries := make([]sdk.ToolExposure, 0, len(latest))
	for _, entry := range latest {
		entries = append(entries, entry)
	}
	slices.SortFunc(entries, func(a, b sdk.ToolExposure) int {
		return cmp.Compare(a.Definition.Name(), b.Definition.Name())
	})
	keep = slices.DeleteFunc(keep, func(entry sdk.ContextMessage) bool { return removed[entry.ID] })
	return toolExposures{entries: entries, protected: keepNames}, keep, nil
}

func schemaOnlyBatch(unit sdk.ContextUnit, exposures int) bool {
	if exposures == 0 || unit.Messages().Len() != 2 {
		return false
	}
	for _, result := range unit.Messages().At(1).Message.ToolResults().All() {
		count := result.SchemaTools().Len()
		if count == 0 {
			return false
		}
		exposures -= count
	}
	return exposures == 0
}
