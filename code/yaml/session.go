// Package yaml loads Zenloop Code configuration from the optional .zenloop layout.
package yaml

import (
	"context"
	"fmt"
	"github.com/tfukaza/zenloop/code/internal/projectpaths"
	agentrecipe "github.com/tfukaza/zenloop/sdk/recipe"
	"slices"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

const rootConfigPath = ".zenloop/config.yaml"
const subagentDirectory = ".zenloop/agents"

// SessionConfig supplies host-owned bindings to file configuration.
type SessionConfig code.Bindings

// Load reads YAML and file catalogs into a Go configuration without binding models.
func Load(ctx context.Context, workingDir string) (code.Config, error) {
	if ctx == nil {
		return code.Config{}, fmt.Errorf("context is required")
	}
	files, err := workspace.Open(workingDir)
	if err != nil {
		return code.Config{}, err
	}
	defer files.Close()
	document, err := load(ctx, files)
	if err != nil {
		return document, err
	}
	err = resolveModelOptions(&document, nil)
	return document, err
}
func load(ctx context.Context, files *workspace.FS) (code.Config, error) {
	return loadWithCatalog(ctx, files, newDefinitionCatalog(files))
}

func loadWithCatalog(ctx context.Context, files *workspace.FS, catalog *definitionCatalog) (code.Config, error) {
	out, err := loadDeclarations(ctx, files, catalog)
	if err != nil {
		return code.Config{}, err
	}
	out.Skills, err = skill.DiscoverOptional(ctx, files, projectpaths.Skills)
	if err != nil {
		return code.Config{}, err
	}
	return out, ctx.Err()
}

func loadDeclarations(ctx context.Context, files *workspace.FS, catalog *definitionCatalog) (code.Config, error) {
	if err := ctx.Err(); err != nil {
		return code.Config{}, err
	}
	root, err := readRootConfig(ctx, files)
	if err != nil {
		return code.Config{}, err
	}
	out := code.Config{MCP: root.MCP, Session: root.Session.settings(), Defaults: root.Defaults, Root: root.Root, Clients: fileClients(root.Session.Clients), Agents: make(map[string]agentrecipe.AgentConfigUpdate), AgentSources: make(map[string]string), SourceTargets: make(map[string]string)}
	if err := catalog.addGroup(ctx, subagentDirectory, "Agent"); err != nil {
		return code.Config{}, err
	}
	for _, file := range catalog.named {
		out.Agents[file.Name] = *file.agent
		out.AgentSources[file.Name] = file.sourcePath
		out.SourceTargets[file.sourcePath] = file.Path
	}
	return out, ctx.Err()
}

// LoadSession explicitly loads files and binds configuration before execution.
func LoadSession(ctx context.Context, cfg SessionConfig) (out code.SessionSetup, err error) {
	defer func() {
		if err != nil {
			out = code.SessionSetup{}
			err = &sdk.ConfigError{Err: err}
		}
	}()
	out, _, _, err = OpenSession(ctx, cfg, OpenOptions{})
	return out, err
}

func bindDocument(ctx context.Context, cfg SessionConfig, document code.Config, retained *model.ClientSet) (code.SessionSetup, error) {
	bindings := code.Bindings(cfg)
	if retained != nil {
		bindings.Clients = retained
	}
	if err := resolveModelOptions(&document, bindings.Clients); err != nil {
		return code.SessionSetup{}, err
	}
	bindings.Tools = append(slices.Clone(bindings.Tools), sdk.ReloadSkillsTool(), sdk.ReloadDocsTool(), sdk.ReloadTool())
	return code.BindSession(ctx, document, bindings)
}

// NewSession explicitly loads file configuration and creates an idle session.
func NewSession(ctx context.Context, cfg SessionConfig) (*sdk.Session, error) {
	setup, err := LoadSession(ctx, cfg)
	if err != nil {
		return nil, err
	}
	return sdk.NewSession(ctx, setup.Root, setup.Config)
}
func loadBaseline(ctx context.Context, files *workspace.FS, clients *model.ClientSet) (code.AgentConfig, map[string]code.ClientDefinition, error) {
	root, err := readRootConfig(ctx, files)
	if err != nil {
		return code.AgentConfig{}, nil, err
	}
	document := code.Config{Defaults: root.Defaults, Root: root.Root, Clients: fileClients(root.Session.Clients)}
	if err := resolveModelOptions(&document, clients); err != nil {
		return code.AgentConfig{}, nil, err
	}
	settings, err := code.ResolveAgentConfig(code.DefaultAgentConfig(), document.Defaults, document.Root)
	return settings, fileClients(root.Session.Clients), err
}

// LoadMCPConfig inspects construction-time server configuration without opening
// connections or resolving model options.
func LoadMCPConfig(ctx context.Context, workingDir string) (code.MCPConfig, error) {
	if ctx == nil {
		return code.MCPConfig{}, fmt.Errorf("context is required")
	}
	files, err := workspace.Open(workingDir)
	if err != nil {
		return code.MCPConfig{}, err
	}
	defer files.Close()
	document, err := readRootConfig(ctx, files)
	if err != nil {
		return code.MCPConfig{}, err
	}
	return document.MCP, nil
}
