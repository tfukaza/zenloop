package main

import (
	"context"
	"github.com/tfukaza/zenloop/code"
	"testing"
)

func TestMCPUnconfiguredStartsNoConnections(t *testing.T) {
	catalog, close, err := openMCP(t.Context(), code.MCPConfig{}, t.TempDir())
	if err != nil || catalog != nil || close == nil {
		t.Fatalf("empty configuration: %v %v", catalog, err)
	}
	if err := close(); err != nil {
		t.Fatal(err)
	}
}
func TestMCPExcludedBuildRejectsConfiguration(t *testing.T) {
	if connectMCP != nil {
		t.Skip("MCP compiled in")
	}
	_, _, err := openMCP(context.Background(), code.MCPConfig{Servers: map[string]code.MCPServerConfig{"fixture": {Command: "python"}}}, t.TempDir())
	if err == nil {
		t.Fatal("excluded build accepted MCP config")
	}
}
