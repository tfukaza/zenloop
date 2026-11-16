// Package yaml loads Zenloop Code configuration from the optional .agent layout.
package yaml

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

const rootConfigPath = ".agent/config.yaml"
const subagentDirectory = ".agent/subagent"
const skillDirectory = ".agent/skills"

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
	return loadConfig(ctx, files, true)
}
func loadConfig(ctx context.Context, files *workspace.FS, discoverSkills bool) (code.Config, error) {
	if err := ctx.Err(); err != nil {
		return code.Config{}, err
	}
	root, err := readRootConfig(ctx, files)
	if err != nil {
		return code.Config{}, err
	}
	out := code.Config{Session: root.Session.settings(), Defaults: root.Defaults, Root: root.Root, Clients: root.clients(), Agents: make(map[string]code.AgentConfigUpdate)}
	entries, err := files.ReadDir(subagentDirectory)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return code.Config{}, err
	}
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".md" {
			continue
		}
		text, err := files.ReadText(ctx, subagentDirectory+"/"+entry.Name(), 0)
		if err != nil {
			return code.Config{}, fmt.Errorf("%s/%s: %w", subagentDirectory, entry.Name(), err)
		}
		agent, err := parseAgentFile(text)
		if err != nil {
			return code.Config{}, err
		}
		if _, ok := out.Agents[*agent.Name]; ok {
			return code.Config{}, fmt.Errorf("duplicate agent %q", *agent.Name)
		}
		out.Agents[*agent.Name] = agent
	}
	index := map[string]skill.Definition{}
	if discoverSkills {
		index, err = discoverSkillIndex(ctx, files)
	}
	if err != nil {
		return code.Config{}, err
	}
	for _, name := range slices.Sorted(maps.Keys(index)) {
		out.Skills = append(out.Skills, index[name])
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
	if ctx == nil {
		return out, fmt.Errorf("context is required")
	}
	files, err := workspace.Open(cfg.WorkingDir)
	if err != nil {
		return code.SessionSetup{}, err
	}
	defer files.Close()
	loaded, err := loadSession(ctx, cfg, files)
	return loaded.SessionSetup, err
}

type loadedSession struct {
	code.SessionSetup
	clients *model.ClientSet
}

func loadSession(ctx context.Context, cfg SessionConfig, files *workspace.FS) (loadedSession, error) {
	document, err := load(ctx, files)
	if err != nil {
		return loadedSession{}, err
	}
	return bindDocument(ctx, cfg, document, files.WorkingDir(), nil)
}
func bindDocument(ctx context.Context, cfg SessionConfig, document code.Config, workingDir string, retained *model.ClientSet) (loadedSession, error) {
	effective := cfg.Clients
	if retained != nil {
		effective = retained
	}
	if err := resolveModelOptions(&document, effective); err != nil {
		return loadedSession{}, err
	}
	bindings := code.Bindings(cfg)
	bindings.Clients = effective
	bindings.WorkingDir = workingDir
	bindings.Tools = append(bindings.Tools, RefreshCatalogsTool(cfg))
	setup, err := code.BindSession(ctx, document, bindings)

	if err != nil {
		return loadedSession{}, err
	}
	return loadedSession{SessionSetup: setup, clients: setup.Root.Clients}, nil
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
	document := code.Config{Defaults: root.Defaults, Root: root.Root, Clients: root.clients()}
	if err := resolveModelOptions(&document, clients); err != nil {
		return code.AgentConfig{}, nil, err
	}
	settings, err := code.ResolveAgentConfig(code.DefaultAgentConfig(), document.Defaults, document.Root)
	return settings, root.clients(), err
}
