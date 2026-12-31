package conversation

import (
	"slices"
	"testing"

	"github.com/tfukaza/zenloop/sdk/model"
)

func TestSearchMatchesRejectReplacedAndRevokedDefinitions(t *testing.T) {
	definition := func(name string) model.ToolDefinition {
		t.Helper()
		d, err := model.NewToolDefinition(model.ToolDefinitionInput{Name: name, Parameters: map[string]any{"type": "object"}})
		if err != nil {
			t.Fatal(err)
		}
		return d.WithExposureVersion(1)
	}
	keep := definition("keep")
	replaced, revoked := definition("replaced"), definition("revoked")
	result := model.NewToolResult(model.ToolResultInput{SchemaTools: []model.ToolDefinition{revoked, keep, replaced}})
	request := model.NewRequest(model.RequestInput{
		Tools:         []model.ToolDefinition{keep.WithDeferred(true), replaced.WithDeferred(true).WithExposureVersion(2)},
		ToolExposures: []model.ToolExposure{{Baseline: true, Definition: keep}, {Baseline: true, Definition: replaced}, {Baseline: true, Definition: revoked}},
	})
	if got := SearchMatches(result, ToolCatalog(request)); !slices.Equal(got, []model.ToolDefinition{keep}) {
		t.Fatalf("stale definitions in replay: %v", got)
	}
	projection, err := HybridTools(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	if projection.CarriedTools.Len() != 1 || projection.CarriedTools.At(0) != keep.WithDeferred(true) {
		t.Fatalf("stale definitions in compacted baseline: %v", projection.CarriedTools)
	}
}
