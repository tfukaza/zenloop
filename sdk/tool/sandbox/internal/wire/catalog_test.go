package wire_test

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool/sandbox/internal/wire"
)

func TestCatalogRoundtripPreservesImmutableDefinitions(t *testing.T) {
	definition, err := model.NewToolDefinition(model.ToolDefinitionInput{Name: "precise", Description: "Exact numeric schemas", Parameters: map[string]any{"type": "object", "properties": map[string]any{"n": map[string]any{"type": "number", "minimum": json.Number("9007199254740993"), "multipleOf": json.Number("1.2300e+09")}}}, OutputSchema: map[string]any{"type": "object", "properties": map[string]any{"n": map[string]any{"type": "integer", "maximum": json.Number("9007199254740995")}}}})
	if err != nil {
		t.Fatal(err)
	}
	var transport bytes.Buffer
	if err := (&wire.Writer{W: &transport}).Write(wire.Frame{Type: "start", Catalog: []model.ToolDefinition{definition}}); err != nil {
		t.Fatal(err)
	}
	frame, err := wire.Read(&transport)
	if err != nil {
		t.Fatal(err)
	}
	if len(frame.Catalog) != 1 {
		t.Fatalf("catalog entries=%d", len(frame.Catalog))
	}
	got := frame.Catalog[0]
	if got.Name() != "precise" || got.Description() != "Exact numeric schemas" || got.Parameters().String() != `{"properties":{"n":{"minimum":9007199254740993,"multipleOf":1.2300e+09,"type":"number"}},"type":"object"}` || got.OutputSchema().String() != `{"properties":{"n":{"maximum":9007199254740995,"type":"integer"}},"type":"object"}` {
		t.Fatalf("catalog definition changed: %s %s %s %s", got.Name(), got.Description(), got.Parameters().String(), got.OutputSchema().String())
	}
	editable := got.Input()
	editable.Parameters["type"] = "array"
	if frame.Catalog[0].Parameters().String() != definition.Parameters().String() {
		t.Fatal("editable catalog schema aliases frozen state")
	}
}
