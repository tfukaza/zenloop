package providerutil_test

import (
	"encoding/json"
	"testing"

	"github.com/tfukaza/zenloop/sdk/provider/internal/providerutil"
)

func TestResponseBlockOwnsInput(t *testing.T) {
	type projection struct {
		Text string
		Data json.RawMessage
	}
	const source = `{"Text":"first","Data":{"number":1.2300e+09},"future":true}`
	raw := []byte(source)
	var block providerutil.ResponseBlock[projection]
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
