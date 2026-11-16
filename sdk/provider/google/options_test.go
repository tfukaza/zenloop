package google

import (
	"encoding/json"
	"testing"
)

func TestDefaultsAndGenerationExtensions(t *testing.T) {
	fields, err := (Options{}).freeze()
	if err != nil || len(fields) != 0 {
		t.Fatalf("defaults: %s %v", fields, err)
	}
	fields, err = (Options{ThinkingSummaries: "auto", ExtraBody: map[string]json.RawMessage{"generation_config": json.RawMessage(`{"future":true}`)}}).freeze()
	if err != nil {
		t.Fatal(err)
	}
	var g map[string]any
	_ = json.Unmarshal(fields["generation_config"], &g)
	if g["thinking_summaries"] != "auto" || g["future"] != true {
		t.Fatal(g)
	}
}
