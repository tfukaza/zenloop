package model

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestProviderMCPRequestSnapshotsAndOmitsResolver(t *testing.T) {
	allowed := []string{"read"}
	r := NewRequest(RequestInput{ProviderMCP: []ProviderMCP{{
		Name: "issues", URL: "https://issues.example/mcp", AllowedTools: allowed,
		Token: func(context.Context) (string, error) { return "secret-fixture", nil },
	}}, ToolNamespaces: []ToolNamespace{{Name: "local", Tools: allowed}}})
	allowed[0] = "write"
	copy := r.Input()
	copy.ProviderMCP[0].AllowedTools[0] = "delete"
	copy.ToolNamespaces[0].Tools[0] = "delete"
	if r.ProviderMCP().At(0).AllowedTools[0] != "read" || r.ToolNamespaces().At(0).Tools[0] != "read" {
		t.Fatal("mutable configuration leaked into request")
	}
	if !r.Equal(r) || r.Equal(NewRequest(copy)) {
		t.Fatal("unexpected request equality")
	}
	raw, err := json.Marshal(r.Input())
	if err != nil || strings.Contains(string(raw), "secret-fixture") || strings.Contains(string(raw), "\"Token\"") {
		t.Fatalf("unexpected serialized request: %s (%v)", raw, err)
	}
}
