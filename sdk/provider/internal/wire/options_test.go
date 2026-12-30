package wire

import (
	"encoding/json"
	"testing"
)

func TestExtensionMerge(t *testing.T) {
	v := struct {
		Reasoning any `json:"reasoning"`
	}{map[string]any{"effort": "high"}}
	got, err := Options(v, map[string]json.RawMessage{"reasoning": json.RawMessage(`{"future":true}`)}, "input")
	if err != nil {
		t.Fatal(err)
	}
	var r map[string]any
	_ = json.Unmarshal(got["reasoning"], &r)
	if r["effort"] != "high" || r["future"] != true {
		t.Fatal(r)
	}
	for _, extra := range []map[string]json.RawMessage{{"input": json.RawMessage(`[]`)}, {"reasoning": json.RawMessage(`{"effort":"low"}`)}, {"reasoning": json.RawMessage(`null`)}, {"future": json.RawMessage(`broken`)}} {
		if _, err := Options(v, extra, "input"); err == nil {
			t.Fatalf("accepted %+v", extra)
		}
	}
}
