package sdk

import (
	"maps"
	"slices"

	"github.com/tfukaza/zenloop/sdk/model"
)

// retainedToolState records the declarations used immediately before an assistant turn.
type retainedToolState struct {
	Model           model.Identity
	Reset           bool
	RestartedPrefix bool
	Carried         []model.ToolDefinition
	Leading         []model.ToolDefinition
	Added           []model.ToolDefinition
	Removed         []string
	Loaded          []model.ToolDefinition
}

func (s *retainedToolState) equal(other *retainedToolState) bool {
	if s == nil || other == nil {
		return s == other
	}
	return s.Model == other.Model && s.Reset == other.Reset && s.RestartedPrefix == other.RestartedPrefix && slices.Equal(s.Carried, other.Carried) && slices.Equal(s.Leading, other.Leading) &&
		slices.Equal(s.Added, other.Added) && slices.Equal(s.Removed, other.Removed) && slices.Equal(s.Loaded, other.Loaded)
}

func definitionsByName(definitions model.List[model.ToolDefinition]) map[string]model.ToolDefinition {
	out := make(map[string]model.ToolDefinition, definitions.Len())
	for _, definition := range definitions.All() {
		out[definition.Name()] = definition
	}
	return out
}

type toolTimeline struct {
	leading     []model.ToolDefinition
	replayStart int
	exposures   []model.ToolExposure
	active      map[string]model.ToolDefinition
	updates     []model.ToolUpdate
}

func (t *toolTimeline) add(state *retainedToolState, identity model.Identity, position int) {
	if state == nil {
		return
	}
	if state.Model != identity {
		*t = toolTimeline{}
		return
	}
	if state.Reset {
		t.leading = slices.Clone(state.Leading)
		t.active = definitionsByName(model.NewList(t.leading))
		t.updates = nil
		t.exposures = nil
		if state.RestartedPrefix {
			t.replayStart = position
		}
		for _, definition := range state.Carried {
			t.recordExposure(definition, position, true)
		}
	}
	if t.active == nil {
		return
	}
	for _, definition := range state.Added {
		t.active[definition.Name()] = definition
	}
	for _, name := range state.Removed {
		delete(t.active, name)
	}
	if len(state.Added)+len(state.Removed) > 0 {
		t.updates = append(t.updates, model.ToolUpdate{BeforeMessage: position, Added: model.NewList(state.Added), Removed: model.NewList(state.Removed)})
	}
	for _, definition := range state.Loaded {
		t.recordExposure(definition, position+1, false)
	}
}

func (t *toolTimeline) recordExposure(definition model.ToolDefinition, position int, baseline bool) {
	t.exposures = append(t.exposures, model.ToolExposure{Definition: definition, BeforeMessage: position, Baseline: baseline})
}

func (t toolTimeline) next(current []model.ToolDefinition, identity model.Identity) *retainedToolState {
	if t.active == nil {
		return &retainedToolState{Model: identity, Reset: true, Leading: slices.Clone(current)}
	}
	change := &retainedToolState{Model: identity}
	for _, definition := range current {
		name := definition.Name()
		if old, found := t.active[name]; found && old == definition {
			continue
		}
		change.Added = append(change.Added, definition)
	}
	desired := definitionsByName(model.NewList(current))
	for _, name := range slices.Sorted(maps.Keys(t.active)) {
		if _, found := desired[name]; found {
			continue
		}
		change.Removed = append(change.Removed, name)
	}
	return change
}

func exposedSearchTools(m model.Model, current []model.ToolDefinition, window ContextWindow, prepared *model.PreparedRequest, result model.Response) (*retainedToolState, map[string]bool) {
	caps := model.ToolLoadingCapabilitiesOf(m)
	identity := model.IdentityOf(m)
	exposed := make(map[string]bool)
	if !caps.ClientSearch && !caps.InlineUpdates && !model.HostedDeferredSearch(m) {
		return nil, exposed
	}
	var timeline toolTimeline
	for i, entry := range window.All() {
		timeline.add(entry.toolState, identity, i)
	}
	next := timeline.next(current, identity)
	restarted, carried := prepared.ToolPrefixRestart()
	active := definitionsByName(model.NewList(current))
	if restarted {
		next = &retainedToolState{Model: identity, Reset: true, RestartedPrefix: true, Leading: slices.Clone(current)}
	} else {
		request := prepared.Request()
		for _, exposure := range request.ToolExposures().All() {
			if !exposure.Baseline && exposure.BeforeMessage <= request.ToolReplayStart() {
				continue
			}
			definition := exposure.Definition
			now := active[definition.Name()]
			if now.Deferred() && now.WithDeferred(false) == definition.WithDeferred(false) {
				exposed[definition.Name()] = true
			} else {
				delete(exposed, definition.Name())
			}
		}
	}
	for _, definition := range carried.All() {
		if now := active[definition.Name()]; now.Deferred() && now == definition {
			if restarted {
				next.Carried = append(next.Carried, definition)
			}
			exposed[definition.Name()] = true
		}
	}
	for _, name := range result.LoadedTools {
		if d, allowed := active[name]; allowed && d.Deferred() && !exposed[name] {
			next.Loaded = append(next.Loaded, d)
			exposed[name] = true
		}
	}
	if !next.Reset && len(next.Added)+len(next.Removed)+len(next.Loaded) == 0 {
		return nil, exposed
	}
	return next, exposed
}
