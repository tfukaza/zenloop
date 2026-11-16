package anthropic

import "testing"

func TestDefaultsAndInterleavedBudget(t *testing.T) {
	fields, err := (Options{}).freeze(4096)
	if err != nil || string(fields["cache_control"]) != `{"type":"ephemeral"}` {
		t.Fatalf("defaults: %s %v", fields, err)
	}
	budget := int64(8192)
	o := Options{Thinking: &ThinkingOptions{Type: "enabled", BudgetTokens: &budget}}
	if _, err := o.freeze(4096); err == nil {
		t.Fatal("oversized manual budget accepted")
	}
	o.Betas = []string{"interleaved-thinking-2025-05-14"}
	if _, err := o.freeze(4096); err != nil {
		t.Fatal(err)
	}
}
