//go:build !zenloop_mcp && !zenloop_all

package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMCPExcludedBuildRejectsGatewayBeforeDocker(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	for _, tc := range []struct {
		name   string
		config string
	}{
		{name: "manifest"},
		{name: "project connector", config: "mcp:\n  servers:\n    fixture:\n      connector: trusted-fixture\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			args := []string{"--cwd", dir, "--tool-container", "worker:fixture", "-p", "fixture"}
			if tc.config == "" {
				args = append(args, "--mcp-connectors", filepath.Join(dir, "missing.yaml"))
			} else {
				configDir := filepath.Join(dir, ".zenloop")
				if err := os.Mkdir(configDir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte(tc.config), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			err := run(t.Context(), args, strings.NewReader(""), io.Discard, io.Discard)
			if err == nil || !strings.Contains(err.Error(), "-tags zenloop_mcp or zenloop_all") {
				t.Fatalf("expected a gateway build requirement before Docker startup, got %v", err)
			}
		})
	}
}
