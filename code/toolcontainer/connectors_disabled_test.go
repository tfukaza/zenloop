//go:build !zenloop_mcp && !zenloop_all

package toolcontainer

import (
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/code"
)

func TestMCPExcludedBuildAllowsOfflineStdio(t *testing.T) {
	manager := &Manager{project: t.TempDir()}
	if err := manager.ValidateMCP(code.MCPConfig{Servers: map[string]code.MCPServerConfig{"fixture": {Command: "fixture"}}}); err != nil {
		t.Fatalf("offline stdio should use the worker adapter: %v", err)
	}
	err := manager.ValidateMCP(code.MCPConfig{Servers: map[string]code.MCPServerConfig{"fixture": {Connector: "trusted-fixture"}}})
	if err == nil || !strings.Contains(err.Error(), "-tags zenloop_mcp or zenloop_all") {
		t.Fatalf("expected a gateway build requirement, got %v", err)
	}
}
