package yaml

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/code/api"
	"github.com/tfukaza/zenloop/sdk"
	mcpcatalog "github.com/tfukaza/zenloop/sdk/mcp/catalog"
	"github.com/tfukaza/zenloop/sdk/model"
)

func TestRecipeRebindsMCPWithoutWritingCredentials(t *testing.T) {
	project := t.TempDir()
	dir := filepath.Join(project, ".zenloop")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(dir, "config.yaml")
	write := func(endpoint, token, variable string) {
		t.Helper()
		data := "mcp:\n  servers:\n    tracker:\n      url: " + endpoint + "\n      headers: {Authorization: " + token + "}\n" +
			"    managed:\n      url: https://gateway.example.test/mcp\n      credential: {source: env, variable: " + variable + "}\n"
		if err := os.WriteFile(config, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const endpoint = "https://mcp.example.test/tools"
	write(endpoint, "first-private-token", "ZENLOOP_FIRST_FIXTURE_TOKEN")
	mcp, err := LoadMCPConfig(t.Context(), project)
	if err != nil {
		t.Fatal(err)
	}
	declaration, err := saveDocumentRecipe(code.Config{MCP: mcp}, SessionConfig{}, definitionSource{}, api.ToolPlacement{})
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(declaration, []byte("first-private-token")) || bytes.Contains(declaration, []byte("ZENLOOP_FIRST_FIXTURE_TOKEN")) {
		t.Fatal("recipe contains an MCP credential")
	}
	write(endpoint, "rotated-private-token", "ZENLOOP_NEXT_FIXTURE_TOKEN")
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
	if ref := mcp.Servers["managed"].Credential; ref == nil || ref.Source != "env" || ref.Variable != "ZENLOOP_NEXT_FIXTURE_TOKEN" {
		t.Fatal("managed credential reference was not rebound from current configuration")
	}
	write("https://other.example.test/tools", "rotated-private-token", "ZENLOOP_NEXT_FIXTURE_TOKEN")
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

type providerMCPFixtureModel struct{}

func (providerMCPFixtureModel) ModelID() string { return "fixture" }
func (providerMCPFixtureModel) ToolHooks() model.ToolHooks {
	return model.ToolHooks{HostedDeferredSearch: func() bool { return true }}
}
func (providerMCPFixtureModel) Generate(context.Context, model.Request) (model.Response, error) {
	panic("binding should not invoke inference")
}

type routedMCPCatalog struct{}

func (routedMCPCatalog) Server(name string) (mcpcatalog.Server, bool) {
	return mcpcatalog.Server{Name: "local", Description: "local catalog"}, name == "local"
}

func TestProviderMCPBindingAndResume(t *testing.T) {
	project := t.TempDir()
	if err := os.Mkdir(filepath.Join(project, ".zenloop"), 0700); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(project, ".zenloop", "config.yaml")
	write := func(connection, variable, allowed string) {
		t.Helper()
		data := "root:\n  model: {id: fixture, discovery: provider}\n  mcp_servers:\n" +
			"    - {name: hosted, allowed_tools: " + allowed + "}\n" +
			"    - {name: unfiltered, exposure: direct}\n" +
			"    - {name: disabled, allowed_tools: []}\n    - {name: local}\n" +
			"mcp:\n  servers:\n    local: {command: fixture, connection: zenloop}\n" +
			"    hosted: {connection: " + connection + ", url: https://gateway.example.test/mcp, description: Issues, credential: {source: env, variable: " + variable + "}}\n" +
			"    unfiltered: {connection: provider, url: https://example.test/open}\n" +
			"    disabled: {connection: provider, url: https://example.test/closed}\n"
		if err := os.WriteFile(config, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("provider", "ZENLOOP_PROVIDER_MCP_FIRST", "[find]")
	t.Setenv("ZENLOOP_PROVIDER_MCP_FIRST", "first-fixture-secret")
	cfg := SessionConfig{WorkingDir: project, ResolveModel: func(_ context.Context, d code.ModelDefinition) (model.Model, error) {
		if d.ID != "fixture" || d.Discovery != model.ToolDiscoveryProvider {
			t.Fatalf("model.discovery did not reach the resolver: %+v", d)
		}
		return providerMCPFixtureModel{}, nil
	}}
	options := OpenOptions{
		Persist: true,
		OpenMCP: func(_ context.Context, c code.MCPConfig, _ string) (code.MCPCatalog, func() error, error) {
			if len(c.Servers) != 1 || c.Servers["local"].Command != "fixture" {
				t.Fatalf("wrong locally connected servers: %+v", c.Servers)
			}
			return routedMCPCatalog{}, func() error { return nil }, nil
		},
	}
	setup, raw, cleanup, err := OpenSession(t.Context(), cfg, options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cleanup() })
	if len(setup.Root.MCPServers) != 4 || setup.Root.MCPServers[2].Description != "local catalog" {
		t.Fatal("missing local namespace description")
	}
	check := func(allServers []sdk.MCPServer, wantToken string) {
		t.Helper()
		servers := slices.DeleteFunc(slices.Clone(allServers), func(server sdk.MCPServer) bool { return server.URL == "" })
		if len(servers) != 3 || servers[0].Name != "disabled" || servers[0].AllowedTools == nil || len(servers[0].AllowedTools) != 0 ||
			servers[2].Name != "unfiltered" || !servers[2].Direct || servers[2].AllowedTools != nil {
			t.Fatalf("provider MCP selection did not preserve direct exposure or allowlist presence: %+v", servers)
		}
		hosted := servers[1]
		if hosted.Name != "hosted" || hosted.Direct || !slices.Equal(hosted.AllowedTools, []string{"find"}) || hosted.Description != "Issues" || hosted.Token == nil {
			t.Fatalf("wrong managed provider binding: %+v", hosted)
		}
		token, err := hosted.Token(t.Context())
		if err != nil || token != wantToken {
			t.Fatalf("provider token was not resolved from the current environment: %v", err)
		}
	}
	check(setup.Root.MCPServers, "first-fixture-secret")
	t.Setenv("ZENLOOP_PROVIDER_MCP_FIRST", "rotated-fixture-secret")
	check(setup.Root.MCPServers, "rotated-fixture-secret")
	if bytes.Contains(raw, []byte("fixture-secret")) || bytes.Contains(raw, []byte("ZENLOOP_PROVIDER_MCP_FIRST")) {
		t.Fatal("MCP credential or reference present in recipe")
	}

	write("provider", "ZENLOOP_PROVIDER_MCP_SECOND", "[other]")
	t.Setenv("ZENLOOP_PROVIDER_MCP_SECOND", "resumed-fixture-secret")
	if _, err := setup.Root.Callbacks.ReloadConfig(t.Context(), setup.Root); err == nil || !strings.Contains(err.Error(), "mcp_servers cannot change") {
		t.Fatalf("reload accepted changed provider MCP assignment: %v", err)
	}
	options.Recipe = raw
	resumed, _, closeResumed, err := OpenSession(t.Context(), cfg, options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = closeResumed() })
	check(resumed.Root.MCPServers, "resumed-fixture-secret")

	write("zenloop", "ZENLOOP_PROVIDER_MCP_SECOND", "[find]")
	if _, _, _, err := OpenSession(t.Context(), cfg, options); err == nil || !strings.Contains(err.Error(), "changed its connection ownership") {
		t.Fatalf("resume accepted changed connection ownership: %v", err)
	}
}
