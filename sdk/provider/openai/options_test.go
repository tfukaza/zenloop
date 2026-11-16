package openai

import (
	"encoding/json"
	"testing"
)

func TestDefaultsAndNestedExtensions(t *testing.T) {
	fields, err := (Options{}).freeze()
	if err != nil || len(fields) != 0 {
		t.Fatalf("defaults: %s %v", fields, err)
	}
	fields, err = (Options{Reasoning: &ReasoningOptions{Summary: "auto"}, ExtraBody: map[string]json.RawMessage{"reasoning": json.RawMessage(`{"future":true}`)}}).freeze()
	if err != nil {
		t.Fatal(err)
	}
	var r map[string]any
	_ = json.Unmarshal(fields["reasoning"], &r)
	if r["summary"] != "auto" || r["future"] != true {
		t.Fatal(r)
	}
}
func TestFunctionToolChoice(t *testing.T) {
	fields, err := (Options{ToolChoice: &ToolChoice{Type: "function", Name: "echo"}}).freeze()
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]string
	_ = json.Unmarshal(fields["tool_choice"], &got)
	if got["type"] != "function" || got["name"] != "echo" {
		t.Fatal(got)
	}
}

func TestPrewarmingCannotDisableGeneration(t *testing.T) {
	_, err := (Options{ExtraBody: map[string]json.RawMessage{"prompt_cache_options": json.RawMessage(`{"prewarm":true}`)}}).freeze()
	if err == nil {
		t.Fatal("prewarm disables generation and must be rejected")
	}
}
