// Package yaml loads ZenLoop Code configuration from the optional .zenloop layout.
package yaml

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"reflect"
	"slices"
	"time"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/code/api"
	"github.com/tfukaza/zenloop/code/internal/projectpaths"
	agentrecipe "github.com/tfukaza/zenloop/code/recipe"
	"github.com/tfukaza/zenloop/code/toolcontainer"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/capability"
	"github.com/tfukaza/zenloop/sdk/credential"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/workspace"
	yamlv3 "go.yaml.in/yaml/v3"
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
	if err := catalog.addGroup(ctx, kindAgent); err != nil {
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

type credentialDefinition struct {
	Source   string  `yaml:"source"`
	Variable *string `yaml:"variable"`
}

type clientDefinition struct {
	Provider   string `yaml:"provider"`
	BaseURL    string `yaml:"base_url"`
	Connection struct {
		Credential credentialDefinition `yaml:"credential"`
		Gateway    *struct {
			URL        string               `yaml:"url"`
			Credential credentialDefinition `yaml:"credential"`
		} `yaml:"gateway"`
	} `yaml:"connection"`
}

type sessionDocument struct {
	ModelRuns          code.ModelRunGrants `yaml:"model_runs"`
	IdleHibernateAfter time.Duration       `yaml:"idle_hibernate_after"`
	Policy             capability.Policy   `yaml:"policy"`
	QueueLimits        struct {
		MaxPending int `yaml:"max_pending"`
		MaxBytes   int `yaml:"max_bytes"`
		BatchSize  int `yaml:"batch_size"`
	} `yaml:"queue_limits"`
	WorkLimits struct {
		MaxBackgroundTools int `yaml:"max_background_tools"`
		MaxSubagentTasks   int `yaml:"max_subagent_tasks"`
	} `yaml:"work_limits"`
	Delivery struct {
		DisableIdleWakeup bool `yaml:"disable_idle_wakeup"`
		Limits            struct {
			MaxMessages      int `yaml:"max_messages"`
			MaxBytes         int `yaml:"max_bytes"`
			MaxRenderedBytes int `yaml:"max_rendered_bytes"`
		} `yaml:"limits"`
	} `yaml:"delivery"`
	Clients map[string]clientDefinition `yaml:"clients"`
}

func (s sessionDocument) settings() code.SessionSettings {
	return code.SessionSettings{ModelRuns: s.ModelRuns, IdleHibernateAfter: s.IdleHibernateAfter, Policy: s.Policy, QueueLimits: sdk.QueueLimits{MaxPending: s.QueueLimits.MaxPending, MaxBytes: s.QueueLimits.MaxBytes, BatchSize: s.QueueLimits.BatchSize}, WorkLimits: sdk.WorkLimits{MaxBackgroundTools: s.WorkLimits.MaxBackgroundTools, MaxSubagentTasks: s.WorkLimits.MaxSubagentTasks}, Delivery: sdk.DeliveryConfig{DisableIdleWakeup: s.Delivery.DisableIdleWakeup, Limits: sdk.DeliveryLimits{MaxMessages: s.Delivery.Limits.MaxMessages, MaxBytes: s.Delivery.Limits.MaxBytes, MaxRenderedBytes: s.Delivery.Limits.MaxRenderedBytes}}}
}

type rootConfig struct {
	MCP      code.MCPConfig                `yaml:"mcp"`
	Session  sessionDocument               `yaml:"session"`
	Defaults agentrecipe.AgentConfigUpdate `yaml:"defaults"`
	Root     agentrecipe.AgentConfigUpdate `yaml:"root"`
}

func fileClients(definitions map[string]clientDefinition) map[string]code.ClientDefinition {
	if definitions == nil {
		return nil
	}
	out := make(map[string]code.ClientDefinition, len(definitions))
	for name, d := range definitions {
		c := provider.ConnectionConfig{Credential: fileCredential(d.Connection.Credential)}
		if g := d.Connection.Gateway; g != nil {
			c.Gateway = &provider.GatewayConfig{URL: g.URL, Credential: fileCredential(g.Credential)}
		}
		out[name] = code.ClientDefinition{Provider: d.Provider, BaseURL: d.BaseURL, Connection: c}
	}
	return out
}

func fileCredential(d credentialDefinition) credential.Config {
	c := credential.Config{Source: credential.Source(d.Source), Variable: variableValue(d.Variable)}
	if c.Source == credential.Keychain {
		c.Store = code.CredentialStore
	}
	return c
}

func variableValue(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func readRootConfig(ctx context.Context, files *workspace.FS) (rootConfig, error) {
	for _, move := range [][2]string{
		{".agent/config.yaml", rootConfigPath},
		{".agent/subagent", subagentDirectory},
		{".agent/docs", projectpaths.Docs},
		{".agent/skills", projectpaths.Skills},
	} {
		if _, err := files.Stat(move[0]); err == nil {
			return rootConfig{}, fmt.Errorf("legacy ZenLoop configuration at %s: migrate to %s", move[0], move[1])
		} else if !errors.Is(err, fs.ErrNotExist) {
			return rootConfig{}, fmt.Errorf("check legacy configuration %s: %w", move[0], err)
		}
	}
	text, err := files.ReadText(ctx, rootConfigPath, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return rootConfig{}, nil
	}
	if err != nil {
		return rootConfig{}, fmt.Errorf("%s: %w", rootConfigPath, err)
	}
	var out rootConfig
	if err := decodeDocument(text, &out); err != nil {
		return rootConfig{}, fmt.Errorf("%s: invalid configuration", rootConfigPath)
	}
	for _, d := range out.Session.Clients {
		if c := d.Connection.Credential; c.Variable != nil && c.Source != "env" {
			return rootConfig{}, errors.New("only env credentials accept variable")
		}
		if g := d.Connection.Gateway; g != nil && g.Credential.Variable != nil && g.Credential.Source != "env" {
			return rootConfig{}, errors.New("only env credentials accept variable")
		}
	}
	for name, d := range fileClients(out.Session.Clients) {
		if !slices.Contains(code.Providers(), d.Provider) {
			return rootConfig{}, fmt.Errorf("client %q: provider is not compiled in", name)
		}
		if err := d.Connection.Validate(); err != nil {
			return rootConfig{}, err
		}
		if d.Connection.Credential.Source == credential.Callback || (d.Connection.Gateway != nil && d.Connection.Gateway.Credential.Source == credential.Callback) {
			return rootConfig{}, errors.New("YAML cannot configure callbacks")
		}
	}

	return out, nil
}

// LoadClientDefinitions validates client declarations without constructing clients or reading secrets.
func LoadClientDefinitions(ctx context.Context, workingDir string) (connection map[string]code.ClientDefinition, err error) {
	if ctx == nil {
		return connection, errors.New("context is required")
	}
	if err := ctx.Err(); err != nil {
		return connection, err
	}
	files, err := workspace.Open(workingDir)
	if err != nil {
		return connection, err
	}
	defer func() { err = errors.Join(err, files.Close()) }()
	root, err := readRootConfig(ctx, files)
	if err != nil {
		return connection, err
	}
	return fileClients(root.Session.Clients), nil
}

func resolveModelOptions(config *code.Config, host *model.ClientSet) error {
	definitions := config.Clients
	if host != nil {
		definitions = make(map[string]code.ClientDefinition)
		for name, c := range host.All() {
			definitions[name] = code.ClientDefinition{Provider: c.ProviderID()}
		}
	} else if definitions == nil {
		definitions = code.DefaultClientDefinitions()
	}
	defaultClient := config.Defaults.Model.Client
	resolve := func(update *agentrecipe.AgentConfigUpdate) error {
		client := defaultClient
		if update.Model.Client != nil {
			client = update.Model.Client
		}
		decode := func(model *agentrecipe.ModelOverrides, inherit *string) error {
			if model.Options == nil {
				return nil
			}
			selected := inherit
			if model.Client != nil {
				selected = model.Client
			}
			if selected == nil {
				names := make([]string, 0, len(definitions))
				for name := range definitions {
					names = append(names, name)
				}
				if len(names) == 1 {
					selected = &names[0]
				} else {
					return fmt.Errorf("model options require a client name")
				}
			}
			definition, ok := definitions[*selected]
			if !ok {
				return fmt.Errorf("model client %q is not configured", *selected)
			}
			options, err := code.NewModelOptions(definition.Provider)
			if err != nil {
				return err
			}
			data, err := yamlv3.Marshal(model.Options)
			if err != nil {
				return err
			}
			if err := decodeStrict(string(data), options); err != nil {
				return fmt.Errorf("model options: %w", err)
			}
			model.Options = options
			return nil
		}
		if err := decode(&update.Model, client); err != nil {
			return err
		}
		return decode(&update.Compaction.Model, client)
	}
	if err := resolve(&config.Defaults); err != nil {
		return err
	}
	if err := resolve(&config.Root); err != nil {
		return err
	}
	for name, value := range config.Agents {
		if err := resolve(&value); err != nil {
			return fmt.Errorf("agent %s: %w", name, err)
		}
		config.Agents[name] = value
	}
	return nil
}

// LoadCompaction reads .zenloop/config.yaml alongside ordinary harness settings,
// applies RootOverrides, and binds the coder's default policy without inference.
// Disabled configuration returns nil. Automatic budgets resolve the effective
// model's input-window metadata at each callback invocation. It does not discover
// agents or skills. Model is not needed when using the callback's agent model.
func LoadCompaction(ctx context.Context, cfg SessionConfig) (callback sdk.ManageContextCallback, err error) {
	defer func() {
		if err != nil {
			callback = nil
			err = &sdk.ConfigError{Err: err}
		}
	}()
	if ctx == nil {
		return nil, errors.New("context is required")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	files, err := workspace.Open(cfg.WorkingDir)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, files.Close()) }()
	baseline, connection, err := loadBaseline(ctx, files, cfg.Clients)
	if err != nil {
		return nil, err
	}
	bindings, err := code.ConfigureClients(code.Bindings(cfg), connection)
	if err != nil {
		return nil, err
	}
	settings, err := code.ResolveAgentConfig(baseline, cfg.RootOverrides)
	if err != nil {
		return nil, err
	}
	identity := model.IdentityOf(bindings.Model)
	return code.BindCompaction(ctx, bindings, settings.Compaction, settings.Model.InputContextWindowTokens, identity)
}

// ToolContainer holds operator approval for one process's offline tool placement.
type ToolContainer struct {
	manager *toolcontainer.Manager
	clients map[string]code.ClientDefinition
}

// ApproveToolContainer snapshots provider bindings and validates offline placement.
func ApproveToolContainer(ctx context.Context, dir, image, connectors string) (*ToolContainer, error) {
	if image == "" {
		if connectors != "" {
			return nil, fmt.Errorf("MCP connector manifest requires a tool container")
		}
		return nil, nil
	}
	if dir == "" {
		dir = "."
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, err
	}
	files, err := workspace.OpenRooted(dir)
	if err != nil {
		return nil, err
	}
	defer files.Close()
	root, err := readRootConfig(ctx, files)
	if err != nil {
		return nil, err
	}
	if err := toolcontainer.ValidateConnectorBuild(connectors, root.MCP); err != nil {
		return nil, err
	}
	manager, err := toolcontainer.New(ctx, dir, image)
	if err != nil {
		return nil, err
	}
	if err := manager.LoadConnectors(ctx, connectors); err != nil {
		return nil, err
	}
	if err := manager.ValidateMCP(root.MCP); err != nil {
		return nil, err
	}
	return &ToolContainer{manager: manager, clients: fileClients(root.Session.Clients)}, nil
}

// Placement returns the effective offline execution policy without starting a container.
func (p *ToolContainer) Placement() api.ToolPlacement {
	if p == nil {
		return api.ToolPlacement{Mode: "host"}
	}
	return api.ToolPlacement{Mode: "offline", ImageID: p.manager.ImageID()}
}

func (p *ToolContainer) approveClients(clients map[string]code.ClientDefinition) error {
	if !reflect.DeepEqual(p.clients, clients) {
		return fmt.Errorf("offline provider bindings changed since startup")
	}
	return nil
}

func openWorkspace(dir string, rooted bool) (*workspace.FS, error) {
	if rooted {
		return workspace.OpenRooted(dir)
	}
	return workspace.Open(dir)
}
