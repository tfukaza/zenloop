package yaml_test

import (
	codeyaml "github.com/tfukaza/zenloop/code/yaml"
	"os"
	"path/filepath"
	"testing"
)

func TestMCPConfigurationLoadsWithoutConnecting(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".zenloop"), 0700); err != nil {
		t.Fatal(err)
	}
	text := "mcp:\n  servers:\n    fixture:\n      command: nonexistent-fixture-command\n      args: [server.py]\n      env: {TOKEN: value}\n      description: Fixture service\n      cwd: servers\n    web:\n      url: https://example.invalid/mcp\n      headers: {Authorization: Bearer-secret}\n"
	if err := os.WriteFile(filepath.Join(dir, ".zenloop/config.yaml"), []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := codeyaml.Load(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	server := cfg.MCP.Servers["fixture"]
	if server.Command != "nonexistent-fixture-command" || len(server.Args) != 1 || server.Env["TOKEN"] != "value" || server.Cwd != "servers" || server.Description != "Fixture service" {
		t.Fatalf("configuration lost: %+v", server)
	}
	web := cfg.MCP.Servers["web"]
	if web.URL != "https://example.invalid/mcp" || web.Headers["Authorization"] != "Bearer-secret" {
		t.Fatalf("HTTP configuration lost: %+v", web)
	}
}

func TestMCPPrepassDoesNotResolveHostModelOptionsOrDiscoverSkills(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".zenloop"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, ".agents/skills/broken"), 0700); err != nil {
		t.Fatal(err)
	}
	text := "defaults:\n  model:\n    options: {host_specific_option: true}\nmcp:\n  servers:\n    fixture:\n      command: nonexistent-fixture-command\n"
	if err := os.WriteFile(filepath.Join(dir, ".zenloop/config.yaml"), []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".agents/skills/broken/SKILL.md"), []byte("malformed skill metadata"), 0600); err != nil {
		t.Fatal(err)
	}
	config, err := codeyaml.LoadMCPConfig(t.Context(), dir)
	if err != nil {
		t.Fatalf("MCP prepass resolved unrelated model/skills: %v", err)
	}
	if config.Servers["fixture"].Command != "nonexistent-fixture-command" {
		t.Fatalf("MCP config lost: %+v", config)
	}
}
