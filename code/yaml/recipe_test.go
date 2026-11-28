package yaml

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/code/api"
)

func TestRecipeRebindsMCPWithoutWritingCredentials(t *testing.T) {
	project := t.TempDir()
	dir := filepath.Join(project, ".zenloop")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(dir, "config.yaml")
	write := func(endpoint, token string) {
		t.Helper()
		data := "mcp:\n  servers:\n    tracker:\n      url: " + endpoint + "\n      headers: {Authorization: " + token + "}\n"
		if err := os.WriteFile(config, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const endpoint = "https://mcp.example.test/tools"
	write(endpoint, "first-private-token")
	mcp, err := LoadMCPConfig(t.Context(), project)
	if err != nil {
		t.Fatal(err)
	}
	declaration, err := saveDocumentRecipe(code.Config{MCP: mcp}, SessionConfig{}, definitionSource{}, api.ToolPlacement{})
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(declaration, []byte("first-private-token")) {
		t.Fatal("recipe contains an MCP credential")
	}
	write(endpoint, "rotated-private-token")
	var saved recipe
	if err := json.Unmarshal(declaration, &saved); err != nil {
		t.Fatal(err)
	}
	current, err := LoadMCPConfig(t.Context(), project)
	if err != nil {
		t.Fatal(err)
	}
	mcp, err = resolveRecipeMCP(current, saved.MCP)
	if err != nil || mcp.Servers["tracker"].Headers["Authorization"] != "rotated-private-token" {
		t.Fatalf("rotation was not resolved: %v", err)
	}
	write("https://other.example.test/tools", "rotated-private-token")
	current, err = LoadMCPConfig(t.Context(), project)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := resolveRecipeMCP(current, saved.MCP); err == nil || !strings.Contains(err.Error(), "changed its command, directory, or URL") {
		t.Fatalf("changed endpoint: %v", err)
	}
}

func TestRecipeRejectsConnectorProfileChange(t *testing.T) {
	document := code.Config{MCP: code.MCPConfig{Servers: map[string]code.MCPServerConfig{
		"issues": {Connector: "read-only"},
	}}}
	raw, err := saveDocumentRecipe(document, SessionConfig{}, definitionSource{}, api.ToolPlacement{})
	if err != nil {
		t.Fatal(err)
	}
	var saved recipe
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatal(err)
	}
	restored, err := resolveRecipeMCP(document.MCP, saved.MCP)
	if err != nil || restored.Servers["issues"].Connector != "read-only" {
		t.Fatalf("restore connector approval: %+v %v", restored, err)
	}
	document.MCP.Servers["issues"] = code.MCPServerConfig{Connector: "write-access"}
	if _, err := resolveRecipeMCP(document.MCP, saved.MCP); err == nil {
		t.Fatal("resume accepted a different connector profile")
	}
}
