package conversation

import (
	"context"
	"fmt"

	"github.com/tfukaza/zenloop/sdk/model"
)

// ProjectToolPrefix applies a provider's reset to the completed portion of a
// request. A newly restarted prefix uses the current catalog as its baseline.
func ProjectToolPrefix(ctx context.Context, req model.Request, restart bool, reset func(context.Context, []model.Message) ([]model.Message, error)) (model.ToolRequestProjection, error) {
	if !restart && req.ToolReplayStart() == 0 {
		return model.ToolRequestProjection{Request: req}, nil
	}
	in := req.Input()
	boundary := in.ToolReplayStart
	if restart {
		boundary = len(in.Messages)
		if in.ActiveTools != nil {
			in.Tools = in.ActiveTools
		}
		in.ToolUpdates = nil
	}
	if boundary < 0 || boundary > len(in.Messages) {
		return model.ToolRequestProjection{}, fmt.Errorf("invalid tool replay boundary %d", boundary)
	}
	for i := boundary - 1; i >= 0; i-- {
		msg := in.Messages[i]
		if msg.Role() == model.Developer {
			continue
		}
		if msg.Role() == model.Assistant && msg.ToolCalls().Len() != 0 {
			return model.ToolRequestProjection{}, model.ErrToolExposureResetUnsafe
		}
		break
	}
	if boundary > 0 {
		prefix, err := reset(ctx, in.Messages[:boundary])
		if err != nil {
			return model.ToolRequestProjection{}, err
		}
		in.Messages = append(prefix, in.Messages[boundary:]...)
	}
	in.ToolReplayStart = boundary
	return model.ToolRequestProjection{Request: model.NewRequest(in), RestartedPrefix: restart}, nil
}

// HybridTools exposes compacted matches at the start of the new prefix. The
// active request catalog still owns the checks on each retained search result.
func HybridTools(ctx context.Context, req model.Request) (model.ToolRequestProjection, error) {
	if err := ctx.Err(); err != nil {
		return model.ToolRequestProjection{}, err
	}
	catalog := ToolCatalog(req)
	baseline := BaselineSearchMatches(req, catalog)
	var carried []model.ToolDefinition
	for _, definition := range req.ActiveTools().All() {
		if baseline[definition.Name()] {
			carried = append(carried, definition)
		}
	}
	return model.ToolRequestProjection{Request: req, CarriedTools: model.NewList(carried)}, nil
}

// ToolCatalog indexes the current definitions, including the deferred catalog.
func ToolCatalog(req model.Request) map[string]model.ToolDefinition {
	catalog := make(map[string]model.ToolDefinition, req.ActiveTools().Len())
	for _, definition := range req.ActiveTools().All() {
		catalog[definition.Name()] = definition
	}
	return catalog
}

// BaselineSearchMatches records valid match names carried through compaction.
func BaselineSearchMatches(req model.Request, catalog map[string]model.ToolDefinition) map[string]bool {
	names := make(map[string]bool)
	for _, exposure := range req.ToolExposures().All() {
		definition := exposure.Definition
		if exposure.Baseline && sameSearchMatch(catalog[definition.Name()], definition) {
			names[definition.Name()] = true
		}
	}
	return names
}

// SearchMatches filters historical definitions against the current granted
// versions. It never turns a revoked or replaced tool into a fresh match.
func SearchMatches(result model.ToolResult, catalog map[string]model.ToolDefinition) []model.ToolDefinition {
	matches := make([]model.ToolDefinition, 0, result.SchemaTools().Len())
	for _, definition := range result.SchemaTools().All() {
		if sameSearchMatch(catalog[definition.Name()], definition) {
			matches = append(matches, definition)
		}
	}
	return matches
}

func sameSearchMatch(current, previous model.ToolDefinition) bool {
	return current.Deferred() && current.WithDeferred(false) == previous.WithDeferred(false)
}
