package providerutil

import (
	"encoding/json"
	"strings"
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
func TestMetadata(t *testing.T) {
	m := MetadataFields(DecodeObject([]byte(`{"id":"response","model":"model","service_tier":"priority","stop_reason":"tool_use","reasoning":{"context":"all_turns"},"input_transformations":[{"type":"thinking_dropped","reason":"prefix_binding_mismatch"}],"content":[{"signature":"secret"}]}`)))
	if m.ResponseID != "response" || m.Model != "model" || m.ServiceTier != "priority" || m.StopReason != "tool_use" || m.ReasoningContext != "all_turns" || len(m.InputTransformations) == 0 {
		t.Fatal(m)
	}
	b, _ := json.Marshal(m)
	if strings.Contains(string(b), "secret") {
		t.Fatal("signature leaked")
	}
}
