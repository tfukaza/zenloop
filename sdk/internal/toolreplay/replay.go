// Package toolreplay tracks native tool declarations across retained model turns.
package toolreplay

import (
	"maps"
	"slices"

	"github.com/tfukaza/zenloop/sdk/model"
)

// State records the declarations used immediately before an assistant turn.
type State struct {
	Model           model.Identity
	Reset           bool
	RestartedPrefix bool
	Carried         []model.ToolDefinition
	Leading         []model.ToolDefinition
	Added           []model.ToolDefinition
	Removed         []string
	Loaded          []model.ToolDefinition
}

func (s *State) Equal(other *State) bool {
	if s == nil || other == nil {
		return s == other
	}
	return s.Model == other.Model && s.Reset == other.Reset && s.RestartedPrefix == other.RestartedPrefix && slices.Equal(s.Carried, other.Carried) && slices.Equal(s.Leading, other.Leading) &&
		slices.Equal(s.Added, other.Added) && slices.Equal(s.Removed, other.Removed) && slices.Equal(s.Loaded, other.Loaded)
}

func DefinitionsByName(definitions model.List[model.ToolDefinition]) map[string]model.ToolDefinition {
	out := make(map[string]model.ToolDefinition, definitions.Len())
	for _, definition := range definitions.All() {
		out[definition.Name()] = definition
	}
	return out
}

type Timeline struct {
	leading     []model.ToolDefinition
	replayStart int
	exposures   []model.ToolExposure
	active      map[string]model.ToolDefinition
	updates     []model.ToolUpdate
}

func (t *Timeline) Add(state *State, identity model.Identity, position int) {
	if state == nil {
		return
	}
	if state.Model != identity {
		*t = Timeline{}
		return
	}
	if state.Reset {
		t.leading = slices.Clone(state.Leading)
		t.active = DefinitionsByName(model.NewList(t.leading))
		t.updates = nil
		t.exposures = nil
		if state.RestartedPrefix {
			t.replayStart = position
		}
		for _, definition := range state.Carried {
			t.RecordExposure(definition, position, true)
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
		t.RecordExposure(definition, position+1, false)
	}
}

func (t *Timeline) RecordExposure(definition model.ToolDefinition, position int, baseline bool) {
	t.exposures = append(t.exposures, model.ToolExposure{Definition: definition, BeforeMessage: position, Baseline: baseline})
}

func (t Timeline) next(current []model.ToolDefinition, identity model.Identity) *State {
	if t.active == nil {
		return &State{Model: identity, Reset: true, Leading: slices.Clone(current)}
	}
	change := &State{Model: identity}
	for _, definition := range current {
		name := definition.Name()
		if old, found := t.active[name]; found && old == definition {
			continue
		}
		change.Added = append(change.Added, definition)
	}
	desired := DefinitionsByName(model.NewList(current))
	for _, name := range slices.Sorted(maps.Keys(t.active)) {
		if _, found := desired[name]; found {
			continue
		}
		change.Removed = append(change.Removed, name)
	}
	return change
}

// Project applies retained declarations after the caller has selected the
// messages and baseline exposures to include in the request.
func (t *Timeline) Project(request *model.RequestInput, identity model.Identity) {
	current := append([]model.ToolDefinition{}, request.Tools...)
	position := len(request.Messages)
	t.Add(t.next(current, identity), identity, position)
	request.Tools, request.ToolUpdates = t.leading, t.updates
	request.ActiveTools = current
	request.ToolReplayStart = t.replayStart
	request.ToolExposures = append(request.ToolExposures, t.exposures...)
}

// AfterResponse records changes and returns the exposed deferred tools that the
// runtime may authorize for this response.
func (t Timeline) AfterResponse(identity model.Identity, current []model.ToolDefinition, prepared *model.PreparedRequest, loaded []string) (*State, map[string]bool) {
	exposed := make(map[string]bool)
	next := t.next(current, identity)
	restarted, carried := prepared.ToolPrefixRestart()
	active := DefinitionsByName(model.NewList(current))
	if restarted {
		next = &State{Model: identity, Reset: true, RestartedPrefix: true, Leading: slices.Clone(current)}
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
	for _, name := range loaded {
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
