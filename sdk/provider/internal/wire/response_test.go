package wire_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/internal/wire"
)

func TestResponseBlockOwnsInput(t *testing.T) {
	type projection struct {
		Text string
		Data json.RawMessage
	}
	const source = `{"Text":"first","Data":{"number":1.2300e+09},"future":true}`
	raw := []byte(source)
	var block wire.ResponseBlock[projection]
	if err := block.UnmarshalJSON(raw); err != nil || block.Err != nil {
		t.Fatalf("decode: %v %v", err, block.Err)
	}
	for i := range raw {
		raw[i] = 'x'
	}
	if block.Native.String() != source || block.Projection.Text != "first" || string(block.Projection.Data) != `{"number":1.2300e+09}` {
		t.Fatal("retained caller-owned input")
	}
	if err := block.UnmarshalJSON([]byte(`null`)); err != nil || block.Err != nil {
		t.Fatalf("null: %v %v", err, block.Err)
	}
	if block.Native.String() != "null" || block.Projection.Text != "" || block.Projection.Data != nil {
		t.Fatal("null did not replace prior projection")
	}
}

func TestMetadata(t *testing.T) {
	m := wire.Metadata(wire.DecodeObject([]byte(`{"id":"response","model":"model","service_tier":"priority","stop_reason":"tool_use","reasoning":{"context":"all_turns"},"input_transformations":[{"type":"thinking_dropped","reason":"prefix_binding_mismatch"}],"content":[{"signature":"secret"}]}`)))
	if want := (model.Metadata{ResponseID: "response", Model: "model", ServiceTier: "priority"}); !reflect.DeepEqual(m, want) {
		t.Fatalf("shared metadata read adapter-owned fields: %+v", m)
	}
	b, _ := json.Marshal(m)
	if strings.Contains(string(b), "secret") {
		t.Fatal("signature leaked")
	}
}
